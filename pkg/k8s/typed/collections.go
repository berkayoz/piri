package typed

import (
	"fmt"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/types"
)

// List is a list-typed field of a typed object (e.g. Container.ports).
// It behaves like a Starlark list (type() is "list"), but every element
// added through append, extend, insert or index assignment is converted and
// checked against the item schema at the call site.
type List struct {
	conv *Converter
	item *types.Field
	path string
	l    *starlark.List
}

// Map is a map-typed field of a typed object (e.g. ObjectMeta.labels).
// It behaves like a Starlark dict (type() is "dict"), but values set through
// d[k] = v, update or setdefault are checked against the value schema.
type Map struct {
	conv *Converter
	item *types.Field
	path string
	d    *starlark.Dict
}

var (
	_ starlark.HasSetIndex     = (*List)(nil)
	_ starlark.Sliceable       = (*List)(nil)
	_ starlark.Sequence        = (*List)(nil)
	_ starlark.Container       = (*List)(nil)
	_ starlark.HasAttrs        = (*List)(nil)
	_ starlark.HasBinary       = (*List)(nil)
	_ starlark.Comparable      = (*List)(nil)
	_ starlark.IterableMapping = (*Map)(nil)
	_ starlark.HasSetKey       = (*Map)(nil)
	_ starlark.HasAttrs        = (*Map)(nil)
	_ starlark.HasBinary       = (*Map)(nil)
	_ starlark.Comparable      = (*Map)(nil)
)

func (c *Converter) newList(item *types.Field, path string, elems []starlark.Value) *List {
	return &List{conv: c, item: item, path: path, l: starlark.NewList(elems)}
}

func (c *Converter) newMap(item *types.Field, path string, size int) *Map {
	return &Map{conv: c, item: item, path: path, d: starlark.NewDict(size)}
}

// ---- List ----

func (l *List) String() string                     { return l.l.String() }
func (l *List) Type() string                       { return "list" }
func (l *List) Freeze()                            { l.l.Freeze() }
func (l *List) Truth() starlark.Bool               { return l.l.Truth() }
func (l *List) Hash() (uint32, error)              { return 0, fmt.Errorf("unhashable type: list") }
func (l *List) Len() int                           { return l.l.Len() }
func (l *List) Index(i int) starlark.Value         { return l.l.Index(i) }
func (l *List) Iterate() starlark.Iterator         { return l.l.Iterate() }
func (l *List) Has(y starlark.Value) (bool, error) { return l.l.Has(y) }

// Slice returns a plain list, like slicing a Starlark list does.
func (l *List) Slice(start, end, step int) starlark.Value { return l.l.Slice(start, end, step) }

func (l *List) elemPath(i int) string { return fmt.Sprintf("%s[%d]", pathOr(l.path), i) }

func (l *List) convert(v starlark.Value, i int) (starlark.Value, error) {
	if v == starlark.None {
		return nil, fmt.Errorf("%s: None is not allowed in lists", l.elemPath(i))
	}
	return l.conv.Convert(l.item, v, l.elemPath(i))
}

func (l *List) SetIndex(i int, v starlark.Value) error {
	cv, err := l.convert(v, i)
	if err != nil {
		return err
	}
	return l.l.SetIndex(i, cv)
}

func (l *List) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	return starlark.CompareDepth(op, l.l, y.(*List).l, depth)
}

// Binary supports list + list (and list * n) and returns a plain list.
func (l *List) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	if o, ok := y.(*List); ok {
		y = o.l
	}
	if side == starlark.Left {
		return starlark.Binary(op, l.l, y)
	}
	return starlark.Binary(op, y, l.l)
}

var listMethods = []string{"append", "clear", "extend", "index", "insert", "pop", "remove"}

func (l *List) AttrNames() []string { return listMethods }

func (l *List) Attr(name string) (starlark.Value, error) {
	switch name {
	case "append":
		return starlark.NewBuiltin("append", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var v starlark.Value
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &v); err != nil {
				return nil, err
			}
			cv, err := l.convert(v, l.l.Len())
			if err != nil {
				return nil, err
			}
			return starlark.None, l.l.Append(cv)
		}), nil
	case "extend":
		return starlark.NewBuiltin("extend", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var it starlark.Iterable
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &it); err != nil {
				return nil, err
			}
			var add []starlark.Value
			iter := it.Iterate()
			defer iter.Done()
			var x starlark.Value
			for n := l.l.Len(); iter.Next(&x); n++ {
				cv, err := l.convert(x, n)
				if err != nil {
					return nil, err
				}
				add = append(add, cv)
			}
			for _, cv := range add {
				if err := l.l.Append(cv); err != nil {
					return nil, err
				}
			}
			return starlark.None, nil
		}), nil
	case "insert":
		return starlark.NewBuiltin("insert", func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var index int
			var v starlark.Value
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &index, &v); err != nil {
				return nil, err
			}
			at := index
			if n := l.l.Len(); at < 0 {
				at = max(n+at, 0)
			} else if at > n {
				at = n
			}
			cv, err := l.convert(v, at)
			if err != nil {
				return nil, err
			}
			return l.delegate(thread, "insert", starlark.Tuple{starlark.MakeInt(index), cv})
		}), nil
	}
	m, err := l.l.Attr(name)
	if m == nil && err == nil {
		return nil, nil
	}
	return m, err
}

func (l *List) delegate(thread *starlark.Thread, name string, args starlark.Tuple) (starlark.Value, error) {
	m, err := l.l.Attr(name)
	if err != nil {
		return nil, err
	}
	return starlark.Call(thread, m, args, nil)
}

// ---- Map ----

func (m *Map) String() string                                     { return m.d.String() }
func (m *Map) Type() string                                       { return "dict" }
func (m *Map) Freeze()                                            { m.d.Freeze() }
func (m *Map) Truth() starlark.Bool                               { return m.d.Truth() }
func (m *Map) Hash() (uint32, error)                              { return 0, fmt.Errorf("unhashable type: dict") }
func (m *Map) Len() int                                           { return m.d.Len() }
func (m *Map) Iterate() starlark.Iterator                         { return m.d.Iterate() }
func (m *Map) Items() []starlark.Tuple                            { return m.d.Items() }
func (m *Map) Keys() []starlark.Value                             { return m.d.Keys() }
func (m *Map) Get(k starlark.Value) (starlark.Value, bool, error) { return m.d.Get(k) }

func (m *Map) convert(k, v starlark.Value) (starlark.Value, error) {
	s, ok := k.(starlark.String)
	if !ok {
		return nil, fmt.Errorf("%skeys must be strings, got %s", prefix(m.path), k.Type())
	}
	if v == starlark.None {
		return nil, fmt.Errorf("%s[%q]: None is not allowed as a value (use pop to remove a key)", pathOr(m.path), string(s))
	}
	return m.conv.Convert(m.item, v, fmt.Sprintf("%s[%q]", pathOr(m.path), string(s)))
}

func (m *Map) SetKey(k, v starlark.Value) error {
	cv, err := m.convert(k, v)
	if err != nil {
		return err
	}
	return m.d.SetKey(k, cv)
}

func (m *Map) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	return starlark.CompareDepth(op, m.d, y.(*Map).d, depth)
}

// Binary supports dict | dict and returns a plain dict.
func (m *Map) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	if o, ok := y.(*Map); ok {
		y = o.d
	}
	if side == starlark.Left {
		return starlark.Binary(op, m.d, y)
	}
	return starlark.Binary(op, y, m.d)
}

var mapMethods = []string{"clear", "get", "items", "keys", "pop", "popitem", "setdefault", "update", "values"}

func (m *Map) AttrNames() []string { return mapMethods }

func (m *Map) Attr(name string) (starlark.Value, error) {
	switch name {
	case "setdefault":
		return starlark.NewBuiltin("setdefault", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var k, dflt starlark.Value = nil, starlark.None
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &k, &dflt); err != nil {
				return nil, err
			}
			if v, found, err := m.d.Get(k); err != nil {
				return nil, err
			} else if found {
				return v, nil
			}
			cv, err := m.convert(k, dflt)
			if err != nil {
				return nil, err
			}
			return cv, m.d.SetKey(k, cv)
		}), nil
	case "update":
		return starlark.NewBuiltin("update", func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if len(args) > 1 {
				return nil, fmt.Errorf("update: got %d arguments, want at most 1", len(args))
			}
			// Build the update in a scratch dict with Starlark's own
			// semantics, then check every entry before applying any.
			tmp := starlark.NewDict(0)
			upd, err := tmp.Attr("update")
			if err != nil {
				return nil, err
			}
			if _, err := starlark.Call(thread, upd, args, kwargs); err != nil {
				return nil, err
			}
			items := tmp.Items()
			conv := make([]starlark.Value, len(items))
			for i, kv := range items {
				if conv[i], err = m.convert(kv[0], kv[1]); err != nil {
					return nil, err
				}
			}
			for i, kv := range items {
				if err := m.d.SetKey(kv[0], conv[i]); err != nil {
					return nil, err
				}
			}
			return starlark.None, nil
		}), nil
	}
	v, err := m.d.Attr(name)
	if v == nil && err == nil {
		return nil, nil
	}
	return v, err
}
