package typed

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"

	"piri.dev/piri/pkg/k8s/types"
)

// KindConstructor is the constructor of a CRD kind. Besides being callable,
// it has a type(path) method that returns a constructor for the nested
// object schema at a field path (docs/04 "@crd"), since CRD sub-schemas are
// anonymous and have no names to export.
type KindConstructor struct {
	conv *Converter
	name string
	def  *types.TypeDef
	fn   *starlark.Builtin
}

var (
	_ starlark.Callable = (*KindConstructor)(nil)
	_ starlark.HasAttrs = (*KindConstructor)(nil)
)

func (k *KindConstructor) String() string        { return "<constructor " + k.name + ">" }
func (k *KindConstructor) Type() string          { return "constructor" }
func (k *KindConstructor) Freeze()               {}
func (k *KindConstructor) Truth() starlark.Bool  { return starlark.True }
func (k *KindConstructor) Hash() (uint32, error) { return starlark.String(k.name).Hash() }
func (k *KindConstructor) Name() string          { return k.name }
func (k *KindConstructor) AttrNames() []string   { return []string{"type"} }

func (k *KindConstructor) CallInternal(thread *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return k.fn.CallInternal(thread, args, kwargs)
}

func (k *KindConstructor) Attr(name string) (starlark.Value, error) {
	if name != "type" {
		return nil, nil
	}
	return starlark.NewBuiltin(k.name+".type", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var path string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &path); err != nil {
			return nil, err
		}
		def, err := k.conv.typeAt(k.def, path)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		return k.conv.subConstructor(k.name+"."+path, def), nil
	}), nil
}

// subConstructor returns the constructor for a nested type, one per type.
func (c *Converter) subConstructor(name string, def *types.TypeDef) *starlark.Builtin {
	if ctor, ok := c.ctors[def]; ok {
		return ctor
	}
	ctor := c.constructor(name, def)
	c.ctors[def] = ctor
	return ctor
}

// typeAt resolves a field path like "spec.endpoints[]" ("[]" selects list
// items and map values) to the object type it names.
func (c *Converter) typeAt(root *types.TypeDef, path string) (*types.TypeDef, error) {
	if path == "" {
		return nil, fmt.Errorf("empty path; want a field path such as \"spec.endpoints[]\"")
	}
	def := root
	var f *types.Field
	seen := ""
	for _, seg := range strings.Split(path, ".") {
		name := strings.TrimRight(seg, "[]")
		items := (len(seg) - len(name)) / 2
		if name == "" || strings.Repeat("[]", items) != seg[len(name):] {
			return nil, fmt.Errorf("invalid path segment %q in %q", seg, path)
		}
		if def == nil {
			return nil, fmt.Errorf("%s is not an object, so it has no field %q", seen, name)
		}
		var ok bool
		f, ok = def.Fields[name]
		if !ok {
			names := make([]string, 0, len(def.Fields))
			for n := range def.Fields {
				names = append(names, n)
			}
			sort.Strings(names)
			where := "the kind"
			if seen != "" {
				where = seen
			}
			return nil, fmt.Errorf("%s has no field %q%s", where, name, hint(name, names))
		}
		seen = join(seen, name)
		for i := 0; i < items; i++ {
			if f.Kind != types.KindArray && f.Kind != types.KindMap {
				return nil, fmt.Errorf("%s is %s, not a list or map, so %q can't select its items", seen, kindWord(f.Kind), "[]")
			}
			f = f.Items
			seen += "[]"
		}
		def = nil
		if f.Kind == types.KindObject {
			def = c.Bundle.Type(f)
		}
	}
	if def == nil {
		hintText := ""
		if f.Kind == types.KindArray || f.Kind == types.KindMap {
			hintText = fmt.Sprintf("; add \"[]\" for its items (%q)", path+"[]")
		}
		return nil, fmt.Errorf("%s is %s, not an object%s", seen, kindWord(f.Kind), hintText)
	}
	return def, nil
}

func kindWord(k string) string {
	switch k {
	case types.KindArray:
		return "a list"
	case types.KindObject:
		return "an object"
	case types.KindMap:
		return "a map"
	case types.KindInteger:
		return "an integer"
	case types.KindIntOrString:
		return "an int-or-string"
	case types.KindAny:
		return "a free-form value"
	}
	return "a " + k
}
