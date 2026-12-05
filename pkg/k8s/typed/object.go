// Package typed implements typed Kubernetes values for Starlark: objects whose
// fields are checked against the Kubernetes OpenAPI schema on construction and
// on assignment.
package typed

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/types"
)

// Object is a typed Kubernetes object or sub-object (e.g. Deployment, Container).
type Object struct {
	conv     *Converter
	def      *types.TypeDef
	typeName string
	fields   map[string]starlark.Value
	frozen   bool
	// Pos is where the object was constructed, or where the dict literal
	// it was converted from was written; zero if unknown.
	Pos syntax.Position
}

var (
	_ starlark.HasAttrs        = (*Object)(nil)
	_ starlark.HasSetField     = (*Object)(nil)
	_ starlark.IterableMapping = (*Object)(nil)
	_ starlark.HasSetKey       = (*Object)(nil)
	_ starlark.Comparable      = (*Object)(nil)
)

// Def returns the object's schema.
func (o *Object) Def() *types.TypeDef { return o.def }

// TypeName is the display type name, e.g. "Deployment".
func (o *Object) TypeName() string { return o.typeName }

// Field returns a field value or nil if unset.
func (o *Object) Field(name string) starlark.Value { return o.fields[name] }

func (o *Object) String() string {
	var sb strings.Builder
	sb.WriteString(o.typeName)
	sb.WriteByte('(')
	for i, k := range o.keys() {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(k)
		sb.WriteString(" = ")
		sb.WriteString(o.fields[k].String())
	}
	sb.WriteByte(')')
	return sb.String()
}

func (o *Object) Type() string         { return o.typeName }
func (o *Object) Truth() starlark.Bool { return starlark.True }
func (o *Object) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: %s", o.typeName)
}

func (o *Object) Freeze() {
	if o.frozen {
		return
	}
	o.frozen = true
	for _, v := range o.fields {
		v.Freeze()
	}
}

func (o *Object) keys() []string {
	ks := make([]string, 0, len(o.fields))
	for k := range o.fields {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

var objectMethods = map[string]func(o *Object) *starlark.Builtin{
	"to_dict": func(o *Object) *starlark.Builtin {
		return starlark.NewBuiltin("to_dict", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			return ToStarlarkDict(o)
		})
	},
	"copy": func(o *Object) *starlark.Builtin {
		return starlark.NewBuiltin("copy", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			return o.deepCopy(), nil
		})
	},
	"get": func(o *Object) *starlark.Builtin {
		return starlark.NewBuiltin("get", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var name string
			var dflt starlark.Value = starlark.None
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &name, &dflt); err != nil {
				return nil, err
			}
			if v, ok := o.fields[name]; ok {
				return v, nil
			}
			if _, known := o.def.Fields[name]; !known && !o.def.Open {
				return nil, o.conv.unknownField(o.typeName, o.def, name)
			}
			return dflt, nil
		})
	},
	// keys, values and items are the read-only methods of a dict (an
	// object's static type is a Mapping[str, Any]), over the set fields.
	"keys": func(o *Object) *starlark.Builtin {
		return o.listMethod("keys", func(k string) starlark.Value { return starlark.String(k) })
	},
	"values": func(o *Object) *starlark.Builtin {
		return o.listMethod("values", func(k string) starlark.Value { return o.fields[k] })
	},
	"items": func(o *Object) *starlark.Builtin {
		return o.listMethod("items", func(k string) starlark.Value { return starlark.Tuple{starlark.String(k), o.fields[k]} })
	},
	"merge": func(o *Object) *starlark.Builtin {
		return starlark.NewBuiltin("merge", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var patch starlark.Value
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &patch); err != nil {
				return nil, err
			}
			if err := o.Merge(patch); err != nil {
				return nil, err
			}
			return starlark.None, nil
		})
	},
}

// listMethod returns a method that lists elem(k) for each set field k, in
// key order.
func (o *Object) listMethod(name string, elem func(k string) starlark.Value) *starlark.Builtin {
	return starlark.NewBuiltin(name, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
			return nil, err
		}
		ks := o.keys()
		out := make([]starlark.Value, len(ks))
		for i, k := range ks {
			out[i] = elem(k)
		}
		return starlark.NewList(out), nil
	})
}

func (o *Object) Attr(name string) (starlark.Value, error) {
	if v, ok := o.fields[name]; ok {
		return v, nil
	}
	if m, ok := objectMethods[name]; ok {
		if _, isField := o.def.Fields[name]; !isField {
			return m(o), nil
		}
	}
	if _, ok := o.def.Fields[name]; ok || o.def.Open {
		return starlark.None, nil
	}
	return nil, o.conv.unknownField(o.typeName, o.def, name)
}

func (o *Object) AttrNames() []string {
	names := make([]string, 0, len(o.def.Fields)+len(objectMethods))
	for k := range o.def.Fields {
		names = append(names, k)
	}
	for k := range objectMethods {
		if _, isField := o.def.Fields[k]; !isField {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

func (o *Object) SetField(name string, v starlark.Value) error {
	if o.frozen {
		return fmt.Errorf("cannot set field %q of frozen %s", name, o.typeName)
	}
	return o.conv.setField(o, name, v, o.typeName)
}

// Mapping interface: obj["field"], "field" in obj, dict(obj), obj.items().

func (o *Object) Get(k starlark.Value) (starlark.Value, bool, error) {
	s, ok := k.(starlark.String)
	if !ok {
		return nil, false, nil
	}
	v, found := o.fields[string(s)]
	return v, found, nil
}

func (o *Object) SetKey(k, v starlark.Value) error {
	s, ok := k.(starlark.String)
	if !ok {
		return fmt.Errorf("%s: field names must be strings, got %s", o.typeName, k.Type())
	}
	return o.SetField(string(s), v)
}

func (o *Object) Items() []starlark.Tuple {
	out := make([]starlark.Tuple, 0, len(o.fields))
	for _, k := range o.keys() {
		out = append(out, starlark.Tuple{starlark.String(k), o.fields[k]})
	}
	return out
}

func (o *Object) Iterate() starlark.Iterator {
	ks := o.keys()
	elems := make([]starlark.Value, len(ks))
	for i, k := range ks {
		elems[i] = starlark.String(k)
	}
	return starlark.NewList(elems).Iterate()
}

func (o *Object) Len() int { return len(o.fields) }

func (o *Object) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	other := y.(*Object)
	switch op {
	case syntax.EQL, syntax.NEQ:
		a, err := ToPlain(o)
		if err != nil {
			return false, err
		}
		b, err := ToPlain(other)
		if err != nil {
			return false, err
		}
		eq := PlainEqual(a, b)
		if op == syntax.EQL {
			return eq, nil
		}
		return !eq, nil
	}
	return false, fmt.Errorf("%s %s %s not supported", o.typeName, op, other.typeName)
}

func (o *Object) deepCopy() *Object {
	c := &Object{conv: o.conv, def: o.def, typeName: o.typeName, fields: make(map[string]starlark.Value, len(o.fields)), Pos: o.Pos}
	for k, v := range o.fields {
		c.fields[k] = deepCopyValue(v)
	}
	return c
}

func deepCopyValue(v starlark.Value) starlark.Value {
	switch x := v.(type) {
	case *Object:
		return x.deepCopy()
	case *List:
		elems := make([]starlark.Value, x.Len())
		for i := range elems {
			elems[i] = deepCopyValue(x.Index(i))
		}
		return x.conv.newList(x.item, x.path, elems)
	case *Map:
		d := x.conv.newMap(x.item, x.path, x.Len())
		for _, kv := range x.Items() {
			_ = d.d.SetKey(kv[0], deepCopyValue(kv[1]))
		}
		return d
	case *starlark.List:
		elems := make([]starlark.Value, x.Len())
		for i := range elems {
			elems[i] = deepCopyValue(x.Index(i))
		}
		return starlark.NewList(elems)
	case *starlark.Dict:
		d := starlark.NewDict(x.Len())
		for _, kv := range x.Items() {
			_ = d.SetKey(kv[0], deepCopyValue(kv[1]))
		}
		return d
	default:
		return v
	}
}

// Merge recursively merges a dict into the object, with the same checks as
// assignment.
func (o *Object) Merge(patch starlark.Value) error {
	if o.frozen {
		return fmt.Errorf("%s: cannot merge into frozen object", o.typeName)
	}
	return o.conv.mergeInto(o, patch, o.typeName)
}

// DeepCopy returns a deep, unfrozen copy of a typed object, list or dict.
// Other values are returned as is.
func DeepCopy(v starlark.Value) starlark.Value { return deepCopyValue(v) }

// SetPos records where an object was built.
func (o *Object) SetPos(p syntax.Position) { o.Pos = p }
