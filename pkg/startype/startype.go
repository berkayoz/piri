// Package startype holds the pieces of piri's static Starlark types that
// several packages share: signatures, named record types (ctx, release,
// ...), struct-like values of those types, and the interfaces through
// which tools (the language server) list and document the fields of a
// type.
//
// The type system itself is go.starlark.net/types (the fork's
// experimental Bazel-style types). Types are compared by identity, so
// every type here must be canonical: built once and shared.
package startype

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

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

// Env maps type names to types, for signatures.
func Env(named ...types.Type) map[string]types.Constructor {
	env := map[string]types.Constructor{}
	for _, t := range named {
		env[t.String()] = types.WrapType(t.String(), t)
	}
	return env
}

// Func is a built-in function with a declared static type.
func Func(name, sig string, env map[string]types.Constructor, fn func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)) *starlark.Builtin {
	return starlark.NewTypedBuiltin(name, fn, Sig(sig, env))
}

// Typed returns a built-in function with the same behavior as b and the
// declared static type of sig. It wraps built-ins of other packages,
// such as go.starlark.net/lib/json.
func Typed(b *starlark.Builtin, sig string, env map[string]types.Constructor) *starlark.Builtin {
	return starlark.NewTypedBuiltin(b.Name(), func(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return b.CallInternal(thread, args, kwargs)
	}, Sig(sig, env))
}

// Fielded is implemented by types whose fields tools can list, such as
// completion in the language server.
type Fielded interface {
	types.Type
	// FieldNames returns the names of the fields and methods, sorted.
	FieldNames() []string
}

// Documented is implemented by types that document themselves and their
// fields, for hover in the language server.
type Documented interface {
	types.Type
	Doc() string
	FieldDoc(name string) string
}

// FieldNames lists the fields of a type that has a known set of them: a
// Fielded type, a struct type, or a built-in type through ctx.
func FieldNames(t types.Type) []string {
	switch t := t.(type) {
	case Fielded:
		return t.FieldNames()
	case *types.StructType:
		return t.FieldNames()
	}
	return nil
}

// A Record is a named type whose values have a fixed set of fields, such
// as Ctx. Its fields are set by Define, which may come after the record
// is used in other types, so that records can refer to each other.
type Record struct {
	types.Base
	name, doc string
	once      sync.Once
	init      func(*Record)
	fields    map[string]types.Type
	docs      map[string]string
	names     []string
	// accept is the assignability of other types to this one (beyond
	// the record itself), or nil.
	accept func(t types.Type, ctx types.Context) bool
	// Tag marks a family of records, for accept functions (for example,
	// every package's Ctx).
	Tag any
}

var (
	_ types.HasFields         = (*Record)(nil)
	_ types.HasAssignableFrom = (*Record)(nil)
	_ Fielded                 = (*Record)(nil)
	_ Documented              = (*Record)(nil)
)

// NewRecord returns a record type. init, if not nil, defines its fields
// when they are first needed (see Define).
func NewRecord(name, doc string, init func(*Record)) *Record {
	return &Record{name: name, doc: doc, init: init}
}

// Define adds a field (or method) of type t.
func (r *Record) Define(name string, t types.Type, doc string) *Record {
	if r.fields == nil {
		r.fields, r.docs = map[string]types.Type{}, map[string]string{}
	}
	if _, dup := r.fields[name]; !dup {
		r.names = append(r.names, name)
		slices.Sort(r.names)
	}
	r.fields[name], r.docs[name] = t, doc
	return r
}

// Accept sets the rule by which other types are assignable to r.
func (r *Record) Accept(f func(t types.Type, ctx types.Context) bool) *Record {
	r.accept = f
	return r
}

func (r *Record) load() {
	r.once.Do(func() {
		if r.init != nil {
			r.init(r)
		}
	})
}

func (r *Record) String() string { return r.name }
func (r *Record) Doc() string    { return r.doc }

func (r *Record) Field(name string, _ types.Context) types.Type {
	r.load()
	return r.fields[name]
}

func (r *Record) FieldDoc(name string) string {
	r.load()
	return r.docs[name]
}

func (r *Record) FieldNames() []string {
	r.load()
	return r.names
}

func (r *Record) AssignableFrom(t types.Type, ctx types.Context) bool {
	return r.accept != nil && r.accept(t, ctx)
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

// A Function is the type of a documented built-in function: a callable
// type with the function's name, docs, and docs of its parameters. Tools
// show them; the checker sees the callable type.
type Function struct {
	*types.GeneralCallable
	Name      string
	Text      string
	ParamDocs map[string]string
}

var _ types.CallableType = (*Function)(nil)

// Doc is the function's documentation.
func (f *Function) Doc() string { return f.Text }

// NewFunction returns the type of built-in name with signature sig, doc,
// and param docs given as name, doc pairs.
func NewFunction(name, sig string, env map[string]types.Constructor, doc string, params ...string) *Function {
	f := &Function{GeneralCallable: Sig(sig, env), Name: name, Text: doc}
	if len(params) > 0 {
		f.ParamDocs = map[string]string{}
		for i := 0; i+1 < len(params); i += 2 {
			f.ParamDocs[params[i]] = params[i+1]
		}
	}
	return f
}

// Builtin is a built-in function of type t.
func Builtin(t *Function, fn func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)) *starlark.Builtin {
	return starlark.NewTypedBuiltin(t.Name, fn, t)
}
