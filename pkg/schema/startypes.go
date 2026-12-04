package schema

// Static types: the s.* functions are typed built-ins, and the values a
// schema describes (ctx.values) have types derived from the schema.

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"go.starlark.net/starlark"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/startype"
)

// SchemaType is the static type of the values the s.* functions return.
var SchemaType = startype.NewRecord("Schema", "A values schema node, made by the s.* functions of @std//schema.", nil)

// StarlarkType reports Schema.
func (v *Value) StarlarkType() st.Type { return SchemaType }

var _ starlark.TypedValue = (*Value)(nil)

var (
	schemaEnv       = startype.Env(SchemaType)
	schemaTypeValue = starlark.NewTypeValue(st.WrapType("Schema", SchemaType))
)

// commonParams are the keyword arguments of every s.* function (common).
// def is the type of the default.
func commonParams(def string) string {
	return "default: " + def + " | None = ..., optional: bool = ..., doc: str = ..., deprecated: str = ..., sensitive: bool = ..., examples: Sequence[Any] = ..."
}

var dslSignatures = map[string]string{
	"string": "(*, min_len: int = ..., max_len: int = ..., pattern: str = ..., format: str = ..., " + commonParams("str") + ") -> Schema",
	"int":    "(*, minimum: int | float = ..., maximum: int | float = ..., " + commonParams("int") + ") -> Schema",
	"number": "(*, minimum: int | float = ..., maximum: int | float = ..., " + commonParams("int | float") + ") -> Schema",
	"bool":   "(*, " + commonParams("bool") + ") -> Schema",
	"any":    "(*, " + commonParams("Any") + ") -> Schema",
	"enum":   "(*values: str | int | float | bool, " + commonParams("str | int | float | bool") + ") -> Schema",
	"list":   "(item: Schema, /, *, min_items: int = ..., max_items: int = ..., unique: bool = ..., " + commonParams("Sequence[Any]") + ") -> Schema",
	"map":    "(item: Schema, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	// Fields are keyword arguments too: an option name holds a field
	// when its value is a schema.
	"object": "(*, additional: bool | Schema = ..., default: Mapping[str, Any] | None | Schema = ..., optional: bool | Schema = ..., doc: str | Schema = ..., deprecated: str | Schema = ..., sensitive: bool | Schema = ..., examples: Sequence[Any] | Schema = ..., **fields: Schema) -> Schema",
	"one_of": "(*alternatives: Schema, " + commonParams("Any") + ") -> Schema",
	"k8s":    "(groupversion: str, type: str, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	"dep":    "(alias: str, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	"crd":    "(groupversion: str, kind: str, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	"error":  `(path: str, message: str) -> struct[{"path": str, "message": str}]`,
}

// dslDocs are the docs of the s.* functions: the function's, then its
// own parameters' as name, doc pairs (commonDocs are added to all but
// s.error).
var dslDocs = map[string][]string{
	"string": {"A string.",
		"min_len", "Minimum length in characters.", "max_len", "Maximum length in characters.",
		"pattern", "RE2 regular expression the whole value must match.", "format", "A named format (see `piri schema formats`)."},
	"int":    {"An integer.", "minimum", "Smallest allowed value.", "maximum", "Largest allowed value."},
	"number": {"A number (int or float).", "minimum", "Smallest allowed value.", "maximum", "Largest allowed value."},
	"bool":   {"A boolean."},
	"any":    {"Any value. An escape hatch: it isn't validated, and `piri lint` warns."},
	"enum":   {"One of the given scalar values."},
	"list": {"A list. Values files replace lists, they never concatenate.",
		"min_items", "Minimum number of items.", "max_items", "Maximum number of items.", "unique", "`True`: items must be distinct."},
	"map": {"A map with free-form string keys and values of one schema."},
	"object": {"An object with named fields. Keyword arguments whose value is a schema are fields; the rest are options. Closed by default: unknown keys are errors.",
		"additional", "`True`: keys that aren't fields are accepted."},
	"one_of": {"A value matching one of the schemas."},
	"k8s":    {"A Kubernetes type, e.g. `s.k8s(\"core/v1\", \"ResourceRequirements\")`. In `ctx.values` the value is a plain dict."},
	"dep":    {"The values schema of an application dependency. Its `default` overrides the dependency's own defaults."},
	"crd":    {"A CRD kind visible to the package (its own CRDs and its direct dependencies')."},
	"error":  {"A validation error for `validate()` to return. path is a values path such as `\".ingress.host\"`."},
}

var commonDocs = []string{
	"default", "Default value. It is validated against the schema when schema.star loads.",
	"optional", "`True`: the value may be absent (None). Exclusive with `default`.",
	"doc", "Description, shown by `piri show values`, in exported JSON Schema and in editors.",
	"deprecated", "Deprecation message; setting the value warns.",
	"sensitive", "`True`: the value is a secret. Rendering warns when it flows into a ConfigMap or an annotation.",
	"examples", "List of example values.",
}

func dslFunc(name string, fn builtinFn) *starlark.Builtin {
	d := dslDocs[name]
	params := d[1:]
	if name != "error" {
		params = append(append([]string(nil), params...), commonDocs...)
	}
	return startype.Builtin(startype.NewFunction("s."+name, dslSignatures[name], schemaEnv, d[0], params...), fn)
}

// Types of values.

// typeCell holds the static type of a schema node (Schema.typ). It is a
// pointer, so a copied node (s.dep) shares its original's type.
type typeCell struct {
	once  sync.Once
	t     st.Type
	input *InputType // InputTypeOf
}

var cellsMu sync.Mutex

func cell(s *Schema) *typeCell {
	cellsMu.Lock()
	defer cellsMu.Unlock()
	if s.typ == nil {
		s.typ = &typeCell{}
	}
	return s.typ
}

// ValuesTypeOf returns the static type of the values root schema s
// describes (ctx.values). It is named Values.
func ValuesTypeOf(s *Schema) st.Type { return valueType(s, "Values", s, nil) }

// valueType returns the type of a value of schema node s (not None: see
// fieldType). name names object types; root and path locate s.
func valueType(s *Schema, name string, root *Schema, path []string) st.Type {
	c := cell(s)
	c.once.Do(func() { c.t = computeValueType(s, name, root, path) })
	return c.t
}

func childPath(path []string, seg string) []string {
	return append(append([]string(nil), path...), seg)
}

// fieldType is the type of a value of s where it may be missing: its
// value type, or None when the schema allows it to be absent.
func fieldType(s *Schema, name string, root *Schema, path []string) st.Type {
	t := valueType(s, name, root, path)
	if nullable(s) {
		return st.Union(t, st.None)
	}
	return t
}

// nullable reports whether a value of s may be None after defaulting
// (applier.walkNode): an optional value without a default, or a None
// default.
func nullable(s *Schema) bool {
	if s.HasDefault {
		return s.Default == nil
	}
	return s.Optional
}

var (
	numberT   = st.Union(st.Int, st.Float)
	anyDict   = st.Dict(st.Str, st.Any)
	anyList   = st.List(st.Any)
	k8sScalar = map[string]st.Type{
		types.KindString:      st.Str,
		types.KindInteger:     st.Int,
		types.KindNumber:      numberT,
		types.KindBoolean:     st.Bool,
		types.KindIntOrString: st.Union(st.Int, st.Str),
		types.KindQuantity:    st.Union(st.Str, st.Int, st.Float),
		types.KindObject:      anyDict,
		types.KindMap:         anyDict,
		types.KindArray:       anyList,
	}
)

func computeValueType(s *Schema, name string, root *Schema, path []string) st.Type {
	switch s.Kind {
	case String:
		return st.Str
	case Int:
		return st.Int
	case Number:
		return numberT
	case Bool:
		return st.Bool
	case Enum:
		var ts []st.Type
		for _, v := range s.EnumValues {
			switch v.(type) {
			case string:
				ts = append(ts, st.Str)
			case int64:
				ts = append(ts, st.Int)
			case float64:
				ts = append(ts, st.Float)
			case bool:
				ts = append(ts, st.Bool)
			}
		}
		return st.Union(ts...)
	case List:
		return st.List(fieldType(s.Items, name+"[]", root, childPath(path, "[]")))
	case Map:
		return st.Dict(st.Str, fieldType(s.Items, name+"[]", root, childPath(path, "*")))
	case Object:
		return &ValuesType{s: s, name: name, root: root, path: path}
	case OneOf:
		ts := make([]st.Type, len(s.Alternatives))
		for i, a := range s.Alternatives {
			ts[i] = valueType(a, name, root, path)
		}
		return st.Union(ts...)
	case K8s:
		// Values of Kubernetes types are plain data (Freeze).
		if s.K8sField != nil {
			if t, ok := k8sScalar[s.K8sField.Kind]; ok {
				return t
			}
		}
	}
	return st.Any
}

// ValuesType is the static type of a values object: ctx.values (named
// Values) or an object in it (Values.image).
type ValuesType struct {
	st.Base
	s    *Schema
	name string
	root *Schema
	path []string
}

// Root returns the root schema of the values (ctx.values's), and Path
// the path of these values in it: field names, "[]" for list items and
// "*" for map values.
func (t *ValuesType) Root() *Schema  { return t.root }
func (t *ValuesType) Path() []string { return t.path }

var (
	_ st.HasFields         = (*ValuesType)(nil)
	_ st.HasFieldNames     = (*ValuesType)(nil)
	_ st.HasConstIndex     = (*ValuesType)(nil)
	_ st.HasSupertypes     = (*ValuesType)(nil)
	_ startype.Fielded     = (*ValuesType)(nil)
	_ startype.Documented  = (*ValuesType)(nil)
	_ starlark.TypedValue  = (*Struct)(nil)
	_ st.HasAssignableFrom = (*ValuesType)(nil)
)

// Schema returns the object schema.
func (t *ValuesType) Schema() *Schema { return t.s }

func (t *ValuesType) String() string { return t.name }
func (t *ValuesType) Doc() string    { return t.s.Doc }

var valuesMethods = map[string]st.Type{
	"get":     startype.Sig("(name: str, default: Any = ..., /) -> Any", nil),
	"to_dict": startype.Sig("() -> dict[str, Any]", nil),
}

func (t *ValuesType) Field(name string, _ st.Context) st.Type {
	if f, ok := t.s.Fields[name]; ok {
		return fieldType(f, t.name+"."+name, t.root, childPath(t.path, name))
	}
	if m, ok := valuesMethods[name]; ok {
		return m
	}
	if t.s.Additional {
		return st.Any
	}
	return nil
}

func (t *ValuesType) FieldDoc(name string) string {
	if f, ok := t.s.Fields[name]; ok {
		return f.Doc
	}
	switch name {
	case "get":
		return "v.get(name, default = None): the field's value, or default if it is None."
	case "to_dict":
		return "v.to_dict(): the values as a plain dict."
	}
	return ""
}

func (t *ValuesType) FieldNames() []string {
	names := make([]string, 0, len(t.s.Fields)+2)
	for k := range t.s.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	return append(names, "get", "to_dict")
}

// IndexType gives v["field"] the field's type (without None: indexing a
// missing value fails rather than giving None).
func (t *ValuesType) IndexType(key string, _ st.Context) (st.Type, bool) {
	if f, ok := t.s.Fields[key]; ok {
		return valueType(f, t.name+"."+key, t.root, childPath(t.path, key)), true
	}
	return nil, !t.s.Additional
}

// Values objects are read-only mappings (they can be passed where a dict
// is accepted, such as a Kubernetes field).
func (t *ValuesType) Supertypes(st.Context) []st.Type {
	return []st.Type{st.Mapping(st.Str, st.Any)}
}

// AssignableFrom accepts the values types of copies of the same schema
// node (s.dep embeds a copy of a dependency's schema).
func (t *ValuesType) AssignableFrom(t2 st.Type, _ st.Context) bool {
	o, ok := t2.(*ValuesType)
	return ok && sameFields(o.s, t.s)
}

func sameFields(a, b *Schema) bool {
	if len(a.Fields) != len(b.Fields) || a.Additional != b.Additional {
		return false
	}
	for k, f := range a.Fields {
		if b.Fields[k] != f {
			return false
		}
	}
	return true
}

// StarlarkType returns the type of the values object.
func (s *Struct) StarlarkType() st.Type {
	if s.schema == nil {
		return st.Any
	}
	name := "Values"
	if s.path != "" {
		name += "." + strings.TrimPrefix(s.path, ".")
	}
	return valueType(s.schema, name, nil, nil)
}

// InputType is the type of the values passed to a render
// (t.render(values = ...), ctx.deps.x.render(values = ...)): any mapping
// with string keys, since such values are partial and are checked when
// they are applied. Tools complete its keys from the schema.
type InputType struct {
	st.Base
	root *Schema
}

var (
	_ st.HasAssignableFrom = (*InputType)(nil)
	_ st.HasSupertypes     = (*InputType)(nil)
)

// InputTypeOf returns the type of values for the root schema s.
func InputTypeOf(s *Schema) *InputType {
	c := cell(s)
	cellsMu.Lock()
	defer cellsMu.Unlock()
	if c.input == nil {
		c.input = &InputType{root: s}
	}
	return c.input
}

// Root returns the schema.
func (t *InputType) Root() *Schema { return t.root }

func (t *InputType) String() string { return "ValuesDict" }

func (t *InputType) Supertypes(st.Context) []st.Type {
	return []st.Type{st.Mapping(st.Str, st.Any)}
}

func (t *InputType) AssignableFrom(t2 st.Type, ctx st.Context) bool {
	switch t2.(type) {
	case *ValuesType, *st.StructType:
		return true
	}
	k, _, ok := st.MappingTypes(t2)
	return ok && st.AssignableFrom(st.Str, k, ctx)
}

// ValuesConstructor is the type constructor named Values: Values is
// values, the type of ctx.values, and Values["image.tag"] the type of a
// value in it (not None: an optional value's annotation adds | None).
// "[]" selects list items and map values ("hosts[]"). Where the values
// type isn't known (Any: libraries, a schema file while it runs), every
// path is Any.
func ValuesConstructor(values st.Type) st.Constructor { return valuesConstructor{values} }

type valuesConstructor struct{ t st.Type }

func (c valuesConstructor) String() string { return "Values" }

func (c valuesConstructor) Apply(args []st.Term) (st.Type, error) {
	switch len(args) {
	case 0:
		return c.t, nil
	case 1:
		if p, ok := args[0].(st.StringTerm); ok {
			vt, ok := c.t.(*ValuesType)
			if !ok {
				return st.Any, nil
			}
			return vt.At(p.Value)
		}
	}
	return nil, fmt.Errorf(`Values takes no type arguments but a values path, as in Values["image.tag"]`)
}

// At returns the type of the values at path within these values.
func (t *ValuesType) At(path string) (st.Type, error) {
	if path == "" {
		return nil, fmt.Errorf(`Values[""]: empty path; want a values path such as "image.tag"`)
	}
	s, name, vpath := t.s, t.name, t.path
	for _, seg := range strings.Split(path, ".") {
		field := strings.TrimRight(seg, "[]")
		items := (len(seg) - len(field)) / 2
		if field == "" || strings.Repeat("[]", items) != seg[len(field):] {
			return nil, fmt.Errorf("%s[%q]: invalid path segment %q", t.name, path, seg)
		}
		if s.Kind != Object {
			return nil, fmt.Errorf("%s[%q]: %s is not an object, so it has no field %q", t.name, path, name, field)
		}
		f, ok := s.Fields[field]
		if !ok {
			if s.Additional {
				return st.Any, nil
			}
			names := make([]string, 0, len(s.Fields))
			for n := range s.Fields {
				names = append(names, n)
			}
			sort.Strings(names)
			return nil, fmt.Errorf("%s[%q]: %s has no field %q%s", t.name, path, name, field, typed.Hint(field, names))
		}
		s, name, vpath = f, name+"."+field, childPath(vpath, field)
		for range items {
			switch s.Kind {
			case List:
				vpath = childPath(vpath, "[]")
			case Map:
				vpath = childPath(vpath, "*")
			default:
				return nil, fmt.Errorf("%s[%q]: %s is not a list or map, so \"[]\" can't select its items", t.name, path, name)
			}
			s, name = s.Items, name+"[]"
		}
	}
	return valueType(s, name, t.root, vpath), nil
}

// ObjectOptions are the keyword arguments of s.object() that are options,
// not fields (when their value isn't a schema).
func ObjectOptions() []string {
	return []string{"additional", "default", "optional", "doc", "deprecated", "sensitive", "examples"}
}
