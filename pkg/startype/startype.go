// Package startype holds the pieces of piri's static Starlark types that
// several packages share: signatures, documented built-ins, record types
// (ctx, release, ...) and their values, and modules whose members are
// typed built-ins.
//
// The type system itself is go.starlark.net/types (the starlark-go
// fork). Types are compared by identity, so every type here must be
// canonical: built once and shared. Records (types.Record) are built
// completely before their first use: NewRecord, then fields.
package startype

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/types"
)

// Sig parses a signature such as "(x: str, /, *, url: bool = ...) -> str"
// (see types.ParseSignature). Names in it are resolved in env, then in
// the universal type names and struct. It panics on a malformed signature: they are
// written in Go source.
func Sig(sig string, env map[string]types.Constructor) *types.GeneralCallable {
	full := maps.Clone(types.Universe)
	full["struct"] = types.StructConstructor
	maps.Copy(full, env)
	t, err := types.ParseSignature(sig, full)
	if err != nil {
		panic(fmt.Sprintf("startype: %v", err))
	}
	return t
}

// Env maps type names to types, for signatures. A record is named by its
// name; other types by their String.
func Env(named ...types.Type) map[string]types.Constructor {
	env := map[string]types.Constructor{}
	for _, t := range named {
		name := t.String()
		if r, ok := t.(*types.Record); ok {
			name = r.Name()
		}
		env[name] = types.WrapType(name, t)
	}
	return env
}

// Func is a built-in function with a declared static type.
func Func(name, sig string, env map[string]types.Constructor, fn func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)) *starlark.Builtin {
	return starlark.NewTypedBuiltin(name, fn, Sig(sig, env))
}

// Typed returns a built-in function with the same behavior as b and the
// declared static type t. It wraps built-ins of other packages, such as
// go.starlark.net/lib/json.
func Typed(b *starlark.Builtin, t types.CallableType) *starlark.Builtin {
	return starlark.NewTypedBuiltin(b.Name(), func(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return b.CallInternal(thread, args, kwargs)
	}, t)
}

// NewFunction returns the documented type of the built-in function name,
// with signature sig, doc, and the docs of its parameters, given as name,
// doc pairs.
func NewFunction(name, sig string, env map[string]types.Constructor, doc string, params ...string) *types.DocumentedCallable {
	var pdocs map[string]string
	if len(params) > 0 {
		pdocs = map[string]string{}
		for i := 0; i+1 < len(params); i += 2 {
			pdocs[params[i]] = params[i+1]
		}
	}
	return types.Document(Sig(sig, env), types.CallableDoc{Name: name, Doc: doc, ParamDocs: pdocs})
}

// Builtin is a built-in function of documented type t, named as t is
// (without any "module." prefix).
func Builtin(t *types.DocumentedCallable, fn func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)) *starlark.Builtin {
	return starlark.NewTypedBuiltin(t.Name(), fn, t)
}

// NewRecord returns a record type with a doc, and the supertypes given.
// Add its fields with Field and Method before its first use.
func NewRecord(name, doc string, supers ...types.Type) *types.Record {
	r := types.NewRecord(name).SetDoc(doc)
	if len(supers) > 0 {
		r.SetSupertypes(supers...)
	}
	return r
}

// Field adds a read-only field (values piri gives Starlark code are
// frozen).
func Field(r *types.Record, name string, t types.Type, doc string) *types.Record {
	return r.AddField(types.RecordField{Name: name, Type: t, Doc: doc, ReadOnly: true})
}

// Method adds a method of type t, documented by doc (or, if empty, by
// the doc of t).
func Method(r *types.Record, name string, t types.CallableType, doc string) *types.Record {
	if doc == "" {
		doc = types.DocOf(t)
	}
	return r.AddField(types.RecordField{Name: name, Type: t, Doc: doc, Method: true})
}

// ModuleType returns the record type of a module of built-ins (json,
// yaml, s, ...): a method per member, of the member's static type. name
// names the record (JsonModule).
func ModuleType(name, doc string, members starlark.StringDict) *types.Record {
	r := NewRecord(name, doc)
	for _, k := range slices.Sorted(maps.Keys(members)) {
		t, ok := starlark.StarlarkType(members[k]).(types.CallableType)
		if !ok {
			panic(fmt.Sprintf("startype: %s.%s is not callable", name, k))
		}
		Method(r, k, t, "")
	}
	return r
}

// NewModule returns a module of built-ins, a frozen record value of type
// r (see ModuleType): attribute k is members[k].
func NewModule(r *types.Record, name string, members starlark.StringDict) *RecordValue {
	return NewRecordValue(r, name, members, nil)
}

// RecordValue is a frozen struct-like value of a record type: ctx,
// ctx.release and so on. It prints like a starlarkstruct.Struct made
// with constructor name.
type RecordValue struct {
	typ    types.Type
	name   string
	fields starlark.StringDict
	// missing formats the error for an unknown field, or nil.
	missing func(name string) error
}

var (
	_ starlark.HasAttrs   = (*RecordValue)(nil)
	_ starlark.TypedValue = (*RecordValue)(nil)
)

// NewRecordValue returns a frozen value of type typ with the given
// fields. missing, if not nil, makes the error for an unknown field.
func NewRecordValue(typ types.Type, name string, fields starlark.StringDict, missing func(name string) error) *RecordValue {
	v := &RecordValue{typ: typ, name: name, fields: fields, missing: missing}
	v.Freeze()
	return v
}

// NewResultValue returns a value of type typ with the given fields, like
// NewRecordValue, but doesn't freeze the fields' values: its fields can't
// be assigned, but values such as lists of copies of objects can be
// changed.
func NewResultValue(typ types.Type, name string, fields starlark.StringDict) *RecordValue {
	return &RecordValue{typ: typ, name: name, fields: fields}
}

func (v *RecordValue) StarlarkType() types.Type { return v.typ }
func (v *RecordValue) Type() string             { return "struct" }
func (v *RecordValue) Freeze()                  { v.fields.Freeze() }
func (v *RecordValue) Truth() starlark.Bool     { return starlark.True }
func (v *RecordValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: %s", v.name)
}
func (v *RecordValue) AttrNames() []string { return v.fields.Keys() }

func (v *RecordValue) Attr(name string) (starlark.Value, error) {
	if x, ok := v.fields[name]; ok {
		return x, nil
	}
	if v.missing != nil {
		return nil, v.missing(name)
	}
	return nil, nil // the interpreter reports "has no .name field"
}

// String formats the value like starlarkstruct: name(a = 1, b = "x").
func (v *RecordValue) String() string {
	var sb strings.Builder
	sb.WriteString(v.name)
	sb.WriteByte('(')
	for i, k := range v.fields.Keys() {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(k)
		sb.WriteString(" = ")
		sb.WriteString(v.fields[k].String())
	}
	sb.WriteByte(')')
	return sb.String()
}
