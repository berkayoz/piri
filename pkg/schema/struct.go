package schema

import (
	"fmt"
	"sort"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/values"
)

// Struct is a frozen values object exposed as ctx.values (and nested objects).
// Fields are accessed as attributes; unknown names are errors with a hint.
type Struct struct {
	schema *Schema
	path   string
	fields map[string]starlark.Value
	names  []string // all schema field names, sorted
	open   bool
}

var (
	_ starlark.HasAttrs        = (*Struct)(nil)
	_ starlark.IterableMapping = (*Struct)(nil)
	_ starlark.Comparable      = (*Struct)(nil)
)

// FreezeOptions controls Freeze.
type FreezeOptions struct {
	// Order is the source key order of maps (Result.Order). Maps iterate in
	// this order; keys without a recorded order follow, sorted.
	Order map[string][]string
	// Reverse iterates every map in reverse order. piri lint renders once
	// more with it to detect output that depends on map iteration order.
	Reverse bool
}

// Freeze converts validated values into frozen Starlark values shaped by the schema.
func Freeze(s *Schema, data any, opts FreezeOptions) (starlark.Value, error) {
	fz := &freezer{FreezeOptions: opts}
	v, err := fz.freeze(s, data, "")
	if err != nil {
		return nil, err
	}
	v.Freeze()
	return v, nil
}

type freezer struct{ FreezeOptions }

func (fz *freezer) keys(m map[string]any, path string) []string {
	ks := values.OrderedKeys(m, fz.Order[path])
	if fz.Reverse {
		for i, j := 0, len(ks)-1; i < j; i, j = i+1, j-1 {
			ks[i], ks[j] = ks[j], ks[i]
		}
	}
	return ks
}

// plain converts an unschematized subtree, keeping map order.
func (fz *freezer) plain(data any, path string) (starlark.Value, error) {
	switch x := data.(type) {
	case map[string]any:
		d := starlark.NewDict(len(x))
		for _, k := range fz.keys(x, path) {
			v, err := fz.plain(x[k], values.Key(path, k))
			if err != nil {
				return nil, err
			}
			_ = d.SetKey(starlark.String(k), v)
		}
		return d, nil
	case []any:
		elems := make([]starlark.Value, len(x))
		for i, e := range x {
			v, err := fz.plain(e, values.Index(path, i))
			if err != nil {
				return nil, err
			}
			elems[i] = v
		}
		return starlark.NewList(elems), nil
	}
	return typed.FromPlain(data)
}

func (fz *freezer) freeze(s *Schema, data any, path string) (starlark.Value, error) {
	if data == nil {
		return starlark.None, nil
	}
	switch s.Kind {
	case Object:
		m, _ := data.(map[string]any)
		st := &Struct{schema: s, path: path, fields: map[string]starlark.Value{}, open: s.Additional}
		for name, fs := range s.Fields {
			st.names = append(st.names, name)
			fv, err := fz.freeze(fs, m[name], values.Key(path, name))
			if err != nil {
				return nil, err
			}
			st.fields[name] = fv
		}
		if s.Additional {
			for k, v := range m {
				if _, ok := s.Fields[k]; ok {
					continue
				}
				fv, err := fz.plain(v, values.Key(path, k))
				if err != nil {
					return nil, err
				}
				st.fields[k] = fv
				st.names = append(st.names, k)
			}
		}
		sort.Strings(st.names)
		return st, nil
	case Map:
		m, _ := data.(map[string]any)
		d := starlark.NewDict(len(m))
		for _, k := range fz.keys(m, path) {
			fv, err := fz.freeze(s.Items, m[k], values.Key(path, k))
			if err != nil {
				return nil, err
			}
			_ = d.SetKey(starlark.String(k), fv)
		}
		return d, nil
	case List:
		xs, _ := data.([]any)
		elems := make([]starlark.Value, len(xs))
		for i, x := range xs {
			fv, err := fz.freeze(s.Items, x, values.Index(path, i))
			if err != nil {
				return nil, err
			}
			elems[i] = fv
		}
		return starlark.NewList(elems), nil
	case OneOf:
		// Shape follows the first alternative that accepts the value.
		for _, alt := range s.Alternatives {
			trial := &applier{vals: values.New(), res: &Result{}}
			trial.walk(alt, data, true, path)
			if len(trial.res.Errors) == 0 {
				return fz.freeze(alt, data, path)
			}
		}
		return fz.plain(data, path)
	default:
		return fz.plain(data, path)
	}
}

func (s *Struct) String() string {
	var b []byte
	b = append(b, "values("...)
	for i, n := range s.names {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, n...)
		b = append(b, " = "...)
		b = append(b, s.fields[n].String()...)
	}
	return string(append(b, ')'))
}

func (s *Struct) Type() string { return "values" }
func (s *Struct) Freeze() {
	for _, v := range s.fields {
		v.Freeze()
	}
}
func (s *Struct) Truth() starlark.Bool  { return starlark.True }
func (s *Struct) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: values") }

func (s *Struct) Attr(name string) (starlark.Value, error) {
	if v, ok := s.fields[name]; ok {
		return v, nil
	}
	switch name {
	case "get":
		return starlark.NewBuiltin("get", s.get), nil
	case "to_dict":
		return starlark.NewBuiltin("to_dict", s.toDict), nil
	case "keys", "values", "items":
		// The read-only methods of a dict (the static type of values
		// objects is a Mapping[str, Any]), over the values that are set.
		return starlark.NewBuiltin(name, s.list), nil
	}
	if s.open {
		return starlark.None, nil
	}
	return nil, fmt.Errorf("values%s has no field %q%s", displayRoot(s.path), name, typed.Hint(name, s.names))
}

func displayRoot(p string) string {
	if p == "" {
		return ""
	}
	return p
}

func (s *Struct) AttrNames() []string {
	return append(append([]string{}, s.names...), "get", "items", "keys", "to_dict", "values")
}

// list implements keys, values and items.
func (s *Struct) list(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	items := s.Items()
	out := make([]starlark.Value, len(items))
	for i, kv := range items {
		switch b.Name() {
		case "keys":
			out[i] = kv[0]
		case "values":
			out[i] = kv[1]
		default:
			out[i] = kv
		}
	}
	return starlark.NewList(out), nil
}

func (s *Struct) get(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	var dflt starlark.Value = starlark.None
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &name, &dflt); err != nil {
		return nil, err
	}
	if v, ok := s.fields[name]; ok && v != starlark.None {
		return v, nil
	}
	return dflt, nil
}

func (s *Struct) toDict(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	return typed.ToStarlarkDict(s)
}

// Mapping: lets values objects be passed wherever a dict is accepted
// (e.g. resources = ctx.values.resources) and supports `"x" in v`, v["x"].

func (s *Struct) Get(k starlark.Value) (starlark.Value, bool, error) {
	ks, ok := k.(starlark.String)
	if !ok {
		return nil, false, nil
	}
	v, found := s.fields[string(ks)]
	if found && v == starlark.None {
		return nil, false, nil
	}
	return v, found, nil
}

func (s *Struct) Items() []starlark.Tuple {
	out := make([]starlark.Tuple, 0, len(s.names))
	for _, n := range s.names {
		if v := s.fields[n]; v != starlark.None {
			out = append(out, starlark.Tuple{starlark.String(n), v})
		}
	}
	return out
}

func (s *Struct) Iterate() starlark.Iterator {
	items := s.Items()
	keys := make([]starlark.Value, len(items))
	for i, kv := range items {
		keys[i] = kv[0]
	}
	return starlark.NewList(keys).Iterate()
}

func (s *Struct) Len() int { return len(s.Items()) }

func (s *Struct) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	if op != syntax.EQL && op != syntax.NEQ {
		return false, fmt.Errorf("values %s values not supported", op)
	}
	a, err := typed.ToPlain(s)
	if err != nil {
		return false, err
	}
	b, err := typed.ToPlain(y)
	if err != nil {
		return false, err
	}
	eq := typed.PlainEqual(a, b)
	return eq == (op == syntax.EQL), nil
}
