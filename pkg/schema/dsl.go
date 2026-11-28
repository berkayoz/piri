package schema

import (
	"fmt"
	"regexp"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/values"
)

// Value wraps a *Schema as a Starlark value.
type Value struct{ S *Schema }

func (v *Value) String() string        { return "<schema " + v.S.Kind + ">" }
func (v *Value) Type() string          { return "schema" }
func (v *Value) Freeze()               {}
func (v *Value) Truth() starlark.Bool  { return starlark.True }
func (v *Value) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: schema") }

// FromStarlark extracts the schema from the `schema` global of schema.star.
func FromStarlark(v starlark.Value) (*Schema, error) {
	sv, ok := v.(*Value)
	if !ok {
		return nil, fmt.Errorf("schema.star: global `schema` must be created with s.object(...), got %s", v.Type())
	}
	if sv.S.Kind != Object {
		return nil, fmt.Errorf("schema.star: top-level schema must be s.object(...), got s.%s", sv.S.Kind)
	}
	return sv.S, nil
}

// ErrorStruct is the constructor tag for s.error() results.
var errorCtor = starlark.String("schema_error")

// Hooks give the DSL access to the package being evaluated. The thread
// identifies the calling package.
type Hooks struct {
	// Dep returns the values schema of the dependency with the given alias.
	Dep func(thread *starlark.Thread, alias string) (*Schema, error)
	// CRD returns a CRD kind visible to the calling package.
	CRD func(thread *starlark.Thread, groupVersion, kind string) (*types.TypeDef, error)
}

// Module returns the @std//schema module, which exports `s`.
func Module(b *types.Bundle, hooks Hooks) starlark.StringDict {
	d := &dsl{bundle: b, hooks: hooks}
	members := starlark.StringDict{
		"string": starlark.NewBuiltin("s.string", d.scalar(String)),
		"int":    starlark.NewBuiltin("s.int", d.scalar(Int)),
		"number": starlark.NewBuiltin("s.number", d.scalar(Number)),
		"bool":   starlark.NewBuiltin("s.bool", d.scalar(Bool)),
		"any":    starlark.NewBuiltin("s.any", d.scalar(Any)),
		"enum":   starlark.NewBuiltin("s.enum", d.enum),
		"list":   starlark.NewBuiltin("s.list", d.list),
		"map":    starlark.NewBuiltin("s.map", d.mapOf),
		"object": starlark.NewBuiltin("s.object", d.object),
		"one_of": starlark.NewBuiltin("s.one_of", d.oneOf),
		"k8s":    starlark.NewBuiltin("s.k8s", d.k8s),
		"dep":    starlark.NewBuiltin("s.dep", d.dep),
		"crd":    starlark.NewBuiltin("s.crd", d.crd),
		"error":  starlark.NewBuiltin("s.error", schemaError),
	}
	return starlark.StringDict{"s": &starlarkstruct.Module{Name: "s", Members: members}}
}

type dsl struct {
	bundle *types.Bundle
	hooks  Hooks
}

type builtinFn = func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)

// common handles keyword arguments shared by every schema type and returns
// the ones it did not consume.
func common(s *Schema, fn string, kwargs []starlark.Tuple, allowed map[string]bool) (rest map[string]starlark.Value, dflt starlark.Value, err error) {
	rest = map[string]starlark.Value{}
	for _, kv := range kwargs {
		k, v := string(kv[0].(starlark.String)), kv[1]
		switch k {
		case "default":
			dflt = v
		case "optional":
			s.Optional = bool(v.Truth())
		case "doc":
			s.Doc, err = str(fn, k, v)
		case "deprecated":
			s.Deprecated, err = str(fn, k, v)
		case "sensitive":
			s.Sensitive = bool(v.Truth())
		case "examples":
			p, perr := typed.ToPlain(v)
			if perr != nil {
				return nil, nil, fmt.Errorf("%s: examples: %v", fn, perr)
			}
			xs, ok := p.([]any)
			if !ok {
				return nil, nil, fmt.Errorf("%s: examples must be a list", fn)
			}
			s.Examples = xs
		default:
			if !allowed[k] {
				return nil, nil, fmt.Errorf("%s: unexpected keyword argument %q", fn, k)
			}
			rest[k] = v
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if dflt != nil && s.Optional {
		return nil, nil, fmt.Errorf("%s: default and optional = True are mutually exclusive", fn)
	}
	return rest, dflt, nil
}

// setDefault converts and validates the default against the schema itself.
func setDefault(s *Schema, fn string, dflt starlark.Value) error {
	if dflt == nil {
		return nil
	}
	p, err := typed.ToPlain(dflt)
	if err != nil {
		return fmt.Errorf("%s: default: %v", fn, err)
	}
	probe := *s
	probe.HasDefault = false
	vals := values.New()
	vals.Data = map[string]any{"v": p}
	res := Apply(&Schema{Kind: Object, Fields: map[string]*Schema{"v": &probe}, FieldOrder: []string{"v"}}, vals)
	if len(res.Errors) > 0 {
		msg := res.Errors[0].Message
		if pth := strings.TrimPrefix(res.Errors[0].Path, ".v"); pth != "" {
			msg = pth + ": " + msg
		}
		return fmt.Errorf("%s: invalid default: %s", fn, msg)
	}
	s.Default, s.HasDefault = res.Data["v"], true
	s.DefaultOrder = map[string][]string{}
	recordOrder(dflt, "", s.DefaultOrder)
	return nil
}

// recordOrder records the key order of every dict inside a Starlark value.
func recordOrder(v starlark.Value, path string, order map[string][]string) {
	switch x := v.(type) {
	case starlark.String, starlark.Bytes:
		return
	case starlark.IterableMapping:
		for _, kv := range x.Items() {
			if k, ok := kv[0].(starlark.String); ok && kv[1] != starlark.None {
				order[path] = append(order[path], string(k))
				recordOrder(kv[1], values.Key(path, string(k)), order)
			}
		}
	case starlark.Indexable:
		for i := 0; i < x.Len(); i++ {
			recordOrder(x.Index(i), values.Index(path, i), order)
		}
	}
}

func str(fn, k string, v starlark.Value) (string, error) {
	s, ok := v.(starlark.String)
	if !ok {
		return "", fmt.Errorf("%s: %s must be a string, got %s", fn, k, v.Type())
	}
	return string(s), nil
}

func intArg(fn, k string, v starlark.Value) (*int, error) {
	i, err := starlark.AsInt32(v)
	if err != nil {
		return nil, fmt.Errorf("%s: %s must be an int", fn, k)
	}
	return &i, nil
}

func numArg(fn, k string, v starlark.Value) (*float64, error) {
	f, ok := starlark.AsFloat(v)
	if !ok {
		return nil, fmt.Errorf("%s: %s must be a number", fn, k)
	}
	return &f, nil
}

func asSchema(fn string, v starlark.Value) (*Schema, error) {
	sv, ok := v.(*Value)
	if !ok {
		return nil, fmt.Errorf("%s: want a schema (e.g. s.string()), got %s", fn, v.Type())
	}
	return sv.S, nil
}

var scalarOpts = map[string]map[string]bool{
	String: {"min_len": true, "max_len": true, "pattern": true, "format": true},
	Int:    {"minimum": true, "maximum": true},
	Number: {"minimum": true, "maximum": true},
	Bool:   {},
	Any:    {},
}

func (d *dsl) scalar(kind string) builtinFn {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		fn := b.Name()
		if len(args) > 0 {
			return nil, fmt.Errorf("%s: unexpected positional arguments", fn)
		}
		s := &Schema{Kind: kind}
		rest, dflt, err := common(s, fn, kwargs, scalarOpts[kind])
		if err != nil {
			return nil, err
		}
		for k, v := range rest {
			switch k {
			case "min_len":
				s.MinLen, err = intArg(fn, k, v)
			case "max_len":
				s.MaxLen, err = intArg(fn, k, v)
			case "minimum":
				s.Min, err = numArg(fn, k, v)
			case "maximum":
				s.Max, err = numArg(fn, k, v)
			case "pattern":
				var p string
				if p, err = str(fn, k, v); err == nil {
					s.Pattern, err = regexp.Compile(p)
				}
			case "format":
				if s.Format, err = str(fn, k, v); err == nil && !knownFormat(s.Format) {
					err = fmt.Errorf("%s: unknown format %q (supported: %s)", fn, s.Format, strings.Join(Formats(), ", "))
				}
			}
			if err != nil {
				return nil, err
			}
		}
		if err := setDefault(s, fn, dflt); err != nil {
			return nil, err
		}
		return &Value{s}, nil
	}
}

func (d *dsl) enum(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	if len(args) == 0 {
		return nil, fmt.Errorf("%s: at least one value is required", fn)
	}
	s := &Schema{Kind: Enum}
	for _, a := range args {
		p, err := typed.ToPlain(a)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", fn, err)
		}
		switch p.(type) {
		case string, int64, float64, bool:
		default:
			return nil, fmt.Errorf("%s: values must be scalars, got %s", fn, a.Type())
		}
		s.EnumValues = append(s.EnumValues, p)
	}
	_, dflt, err := common(s, fn, kwargs, nil)
	if err != nil {
		return nil, err
	}
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

func (d *dsl) list(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	if len(args) != 1 {
		return nil, fmt.Errorf("%s: want exactly one positional argument (the item schema)", fn)
	}
	item, err := asSchema(fn, args[0])
	if err != nil {
		return nil, err
	}
	s := &Schema{Kind: List, Items: item}
	rest, dflt, err := common(s, fn, kwargs, map[string]bool{"min_items": true, "max_items": true, "unique": true})
	if err != nil {
		return nil, err
	}
	for k, v := range rest {
		switch k {
		case "min_items":
			s.MinItems, err = intArg(fn, k, v)
		case "max_items":
			s.MaxItems, err = intArg(fn, k, v)
		case "unique":
			s.Unique = bool(v.Truth())
		}
		if err != nil {
			return nil, err
		}
	}
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

func (d *dsl) mapOf(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	if len(args) != 1 {
		return nil, fmt.Errorf("%s: want exactly one positional argument (the value schema)", fn)
	}
	item, err := asSchema(fn, args[0])
	if err != nil {
		return nil, err
	}
	s := &Schema{Kind: Map, Items: item}
	_, dflt, err := common(s, fn, kwargs, nil)
	if err != nil {
		return nil, err
	}
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

// object: keyword arguments whose value is a schema are fields; the rest are
// options. This lets a field be called "doc" or "optional".
func (d *dsl) object(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	if len(args) > 0 {
		return nil, fmt.Errorf("%s: fields must be keyword arguments (e.g. s.object(name = s.string()))", fn)
	}
	s := &Schema{Kind: Object, Fields: map[string]*Schema{}}
	var opts []starlark.Tuple
	for _, kv := range kwargs {
		if sv, ok := kv[1].(*Value); ok {
			name := string(kv[0].(starlark.String))
			s.Fields[name] = sv.S
			s.FieldOrder = append(s.FieldOrder, name)
			continue
		}
		opts = append(opts, kv)
	}
	rest, dflt, err := common(s, fn, opts, map[string]bool{"additional": true})
	if err != nil {
		return nil, err
	}
	if v, ok := rest["additional"]; ok {
		s.Additional = bool(v.Truth())
	}
	// An object default is the lowest values layer for the whole object:
	// values that set part of the object merge over it (maps merge, lists
	// replace), and fields neither set covers fall back to field defaults.
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

func (d *dsl) oneOf(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	if len(args) < 2 {
		return nil, fmt.Errorf("%s: want at least two alternatives", fn)
	}
	s := &Schema{Kind: OneOf}
	for _, a := range args {
		alt, err := asSchema(fn, a)
		if err != nil {
			return nil, err
		}
		s.Alternatives = append(s.Alternatives, alt)
	}
	_, dflt, err := common(s, fn, kwargs, nil)
	if err != nil {
		return nil, err
	}
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

func (d *dsl) k8s(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	var gv, name string
	if err := starlark.UnpackPositionalArgs(fn, args, nil, 2, &gv, &name); err != nil {
		return nil, err
	}
	mod := d.bundle.Module(gv)
	if mod == nil {
		return nil, fmt.Errorf("%s: unknown Kubernetes module %q%s", fn, gv, typed.ModuleHint(gv, d.bundle.Modules()))
	}
	td := mod[name]
	if td == nil {
		names := make([]string, 0, len(mod))
		for n := range mod {
			names = append(names, n)
		}
		return nil, fmt.Errorf("%s: %s has no type %q%s", fn, gv, name, typed.Hint(name, names))
	}
	s := &Schema{Kind: K8s, K8sType: gv + "." + name, K8sField: &types.Field{Kind: types.KindObject, Obj: td}, k8sBundle: d.bundle}
	_, dflt, err := common(s, fn, kwargs, nil)
	if err != nil {
		return nil, err
	}
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

// dep embeds a dependency's values schema (docs/05 "Exposing dependency
// values"). Its default holds the parent's overrides of the dependency's
// own defaults: dependency defaults < s.dep default < user values.
func (d *dsl) dep(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	var alias string
	if err := starlark.UnpackPositionalArgs(fn, args, nil, 1, &alias); err != nil {
		return nil, err
	}
	if d.hooks.Dep == nil {
		return nil, fmt.Errorf("%s: dependency schemas are not available here", fn)
	}
	depSchema, err := d.hooks.Dep(thread, alias)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", fn, err)
	}
	s := *depSchema
	s.Default, s.HasDefault, s.DefaultOrder, s.Optional = nil, false, nil, false
	s.DepAlias = alias
	_, dflt, err := common(&s, fn, kwargs, nil)
	if err != nil {
		return nil, err
	}
	if err := setDefault(&s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{&s}, nil
}

// crd embeds the schema of a CRD kind from @crd (docs/05).
func (d *dsl) crd(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	fn := b.Name()
	var gv, name string
	if err := starlark.UnpackPositionalArgs(fn, args, nil, 2, &gv, &name); err != nil {
		return nil, err
	}
	if d.hooks.CRD == nil {
		return nil, fmt.Errorf("%s: CRD types are not available here", fn)
	}
	td, err := d.hooks.CRD(thread, gv, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", fn, err)
	}
	s := &Schema{Kind: K8s, K8sType: gv + "." + name, K8sField: &types.Field{Kind: types.KindObject, Obj: td}, k8sBundle: d.bundle}
	_, dflt, err := common(s, fn, kwargs, nil)
	if err != nil {
		return nil, err
	}
	if err := setDefault(s, fn, dflt); err != nil {
		return nil, err
	}
	return &Value{s}, nil
}

func schemaError(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var path, msg string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &path, "message", &msg); err != nil {
		return nil, err
	}
	return starlarkstruct.FromStringDict(errorCtor, starlark.StringDict{
		"path":    starlark.String(path),
		"message": starlark.String(msg),
	}), nil
}

// ParseValidateResult converts the return value of validate(values).
func ParseValidateResult(v starlark.Value) ([]Problem, error) {
	if v == starlark.None {
		return nil, nil
	}
	it, ok := v.(starlark.Iterable)
	if !ok {
		return nil, fmt.Errorf("validate() must return a list of errors or None, got %s", v.Type())
	}
	var out []Problem
	iter := it.Iterate()
	defer iter.Done()
	var x starlark.Value
	for iter.Next(&x) {
		switch e := x.(type) {
		case starlark.String:
			out = append(out, Problem{Message: string(e)})
		case *starlarkstruct.Struct:
			if e.Constructor() != errorCtor {
				return nil, fmt.Errorf("validate(): list items must be strings or s.error(...), got struct")
			}
			p, _ := e.Attr("path")
			m, _ := e.Attr("message")
			out = append(out, Problem{Path: string(p.(starlark.String)), Message: string(m.(starlark.String))})
		default:
			return nil, fmt.Errorf("validate(): list items must be strings or s.error(...), got %s", x.Type())
		}
	}
	return out, nil
}
