package schema

// Static types: the s.* functions are typed built-ins, and the values a
// schema describes (ctx.values) have types derived from the schema.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

	"go.starlark.net/starlark"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/startype"
)

// SchemaType is the static type of the values the s.* functions return.
var SchemaType = startype.NewRecord("Schema", "A values schema node, made by the s.* functions of @std//schema.")

// StarlarkType reports Schema.
func (v *Value) StarlarkType() st.Type { return SchemaType }

var _ starlark.TypedValue = (*Value)(nil)

var schemaTypeValue = starlark.NewTypeValue(st.WrapType("Schema", SchemaType))

// ErrorType is the type of s.error(...) results.
var ErrorType = func() *st.Record {
	r := startype.NewRecord("ValidationError", "A values validation error, made by s.error for validate() to return.")
	startype.Field(r, "path", st.Str, "The values path, such as \".ingress.host\".")
	startype.Field(r, "message", st.Str, "The error message.")
	return r
}()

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
	"k8s":    "(groupversion: K8sGroupVersion, type: K8sTypeName, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	"dep":    "(alias: str, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	"crd":    "(groupversion: str, kind: str, /, *, " + commonParams("Mapping[str, Any]") + ") -> Schema",
	"error":  "(path: str, message: str) -> ValidationError",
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
	"k8s": {"A Kubernetes type, e.g. `s.k8s(\"core/v1\", \"ResourceRequirements\")`. In `ctx.values` the value is a plain dict.",
		"groupversion", "The @k8s module, such as \"core/v1\".", "type", "The type's name in the module."},
	"dep":   {"The values schema of an application dependency. Its `default` overrides the dependency's own defaults.", "alias", "The dependency's alias in piri.yaml."},
	"crd":   {"A CRD kind visible to the package (its own CRDs and its direct dependencies').", "groupversion", "The @crd module, such as \"monitoring.coreos.com/v1\".", "kind", "The kind."},
	"error": {"A validation error for `validate()` to return. path is a values path such as `\".ingress.host\"`."},
}

var commonDocs = []string{
	"default", "Default value. It is validated against the schema when schema.star loads.",
	"optional", "`True`: the value may be absent (None). Exclusive with `default`.",
	"doc", "Description, shown by `piri show values`, in exported JSON Schema and in editors.",
	"deprecated", "Deprecation message; setting the value warns.",
	"sensitive", "`True`: the value is a secret. Rendering warns when it flows into a ConfigMap or an annotation.",
	"examples", "List of example values.",
}

// DSLTypes are the static types of @std//schema for one type bundle.
type DSLTypes struct {
	// Module is the type of s.
	Module *st.Record
	// GroupVersions and TypeNames are the literal types of the
	// arguments of s.k8s: the bundle's @k8s modules, and the names of
	// their types.
	GroupVersions, TypeNames st.Type
}

var (
	dslTypesMu sync.Mutex
	dslTypes   = map[*types.Bundle]*DSLTypes{}
)

// DSLTypesOf returns the static types of @std//schema for bundle b.
func DSLTypesOf(b *types.Bundle) *DSLTypes {
	dslTypesMu.Lock()
	defer dslTypesMu.Unlock()
	if t, ok := dslTypes[b]; ok {
		return t
	}
	var gvs, names []st.Type
	seen := map[string]bool{}
	for _, m := range b.Modules() {
		gvs = append(gvs, st.Literal(m))
		for n := range b.Module(m) {
			if !seen[n] {
				seen[n] = true
				names = append(names, st.Literal(n))
			}
		}
	}
	slices.SortFunc(names, func(a, b st.Type) int { return strings.Compare(a.String(), b.String()) })
	t := &DSLTypes{GroupVersions: st.Union(gvs...), TypeNames: st.Union(names...)}
	env := startype.Env(SchemaType, ErrorType)
	env["K8sGroupVersion"] = st.WrapType("K8sGroupVersion", t.GroupVersions)
	env["K8sTypeName"] = st.WrapType("K8sTypeName", t.TypeNames)
	t.Module = startype.NewRecord("SchemaModule", "The values schema DSL of @std//schema.")
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range dslSignatures {
			if !yield(k) {
				return
			}
		}
	}) {
		startype.Method(t.Module, name, dslFuncType(name, env), "")
	}
	dslTypes[b] = t
	return t
}

func dslFuncType(name string, env map[string]st.Constructor) *st.DocumentedCallable {
	d := dslDocs[name]
	params := d[1:]
	if name != "error" {
		params = append(append([]string(nil), params...), commonDocs...)
	}
	return startype.NewFunction("s."+name, dslSignatures[name], env, d[0], params...)
}

func dslFunc(t *DSLTypes, name string, fn builtinFn) *starlark.Builtin {
	return startype.Builtin(t.Module.Field(name, nil).(*st.DocumentedCallable), fn)
}

// Types of values.

// typeCell holds the static types of a schema node (Schema.typ). It is a
// pointer, so a copied node (s.dep) shares its original's types.
type typeCell struct {
	once      sync.Once
	t         st.Type
	inputOnce sync.Once
	input     st.Type // InputTypeOf, for root schemas
	// names are the record names used in the values of a root schema.
	names map[string]bool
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
// describes (ctx.values): a record named Values, whose nested objects
// are records named by their path (ValuesImage for .image).
func ValuesTypeOf(s *Schema) st.Type {
	return valueType(s, "", &namer{used: map[string]bool{}})
}

// A namer names the records of one root schema's values uniquely.
type namer struct{ used map[string]bool }

func (n *namer) name(path string) string {
	base := "Values" + camel(path)
	name := base
	for i := 2; n.used[name]; i++ {
		name = fmt.Sprintf("%s%d", base, i)
	}
	n.used[name] = true
	return name
}

// camel names a values path: "redis.auth" is RedisAuth; "[]" and "*"
// (list items and map values) add nothing.
func camel(path string) string {
	var sb strings.Builder
	upper := true
	for _, r := range path {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if upper {
				r = unicode.ToUpper(r)
				upper = false
			}
			sb.WriteRune(r)
		default:
			upper = true
		}
	}
	return sb.String()
}

// valueType returns the type of a value of schema node s (not None: see
// fieldType), at path within its root.
func valueType(s *Schema, path string, n *namer) st.Type {
	c := cell(s)
	c.once.Do(func() { c.t = computeValueType(s, path, n) })
	return c.t
}

// fieldType is the type of a value of s where it may be missing: its
// value type, or None when the schema allows it to be absent.
func fieldType(s *Schema, path string, n *namer) st.Type {
	t := valueType(s, path, n)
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
		types.KindMap:         anyDict,
		types.KindArray:       anyList,
	}
)

func enumType(values []any) st.Type {
	var ts []st.Type
	for _, v := range values {
		switch v := v.(type) {
		case string:
			ts = append(ts, st.Literal(v))
		case int64:
			ts = append(ts, st.Int)
		case float64:
			ts = append(ts, st.Float)
		case bool:
			ts = append(ts, st.Bool)
		}
	}
	return st.Union(ts...)
}

func computeValueType(s *Schema, path string, n *namer) st.Type {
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
		return enumType(s.EnumValues)
	case List:
		return st.List(fieldType(s.Items, path+"[]", n))
	case Map:
		return st.Dict(st.Str, fieldType(s.Items, path+".*", n))
	case Object:
		if s.DepAlias != "" && path != "" {
			// A dependency's values: its own Values record (the node
			// shares the dependency's root schema's types).
			return valuesRecord(s, "", &namer{used: map[string]bool{}})
		}
		return valuesRecord(s, path, n)
	case OneOf:
		ts := make([]st.Type, len(s.Alternatives))
		for i, a := range s.Alternatives {
			ts[i] = valueType(a, path, n)
		}
		return st.Union(ts...)
	case K8s:
		// Values of Kubernetes types are plain data (Freeze): dicts of
		// the type's dict shape.
		if s.K8sField != nil {
			if t, ok := k8sScalar[s.K8sField.Kind]; ok {
				return t
			}
			if def := s.K8sField.Obj; def != nil && s.k8sBundle != nil {
				if len(def.Fields) == 0 && def.Open {
					return anyDict
				}
				return typed.NewConverter(s.k8sBundle).Record(def).DictShape()
			}
		}
	}
	return st.Any
}

// valuesRecord returns the record of a values object.
func valuesRecord(s *Schema, path string, n *namer) *st.Record {
	r := startype.NewRecord(n.name(path), s.Doc, st.Mapping(st.Str, st.Any))
	for _, k := range fieldOrder(s) {
		f := s.Fields[k]
		startype.Field(r, k, fieldType(f, joinValuesPath(path, k), n), fieldDoc(f))
	}
	if _, ok := s.Fields["to_dict"]; !ok {
		startype.Method(r, "to_dict", toDictType, "Returns the values as a plain dict.")
	}
	return r
}

// fieldDoc documents a values field: its doc, default and deprecation.
func fieldDoc(f *Schema) string {
	doc := f.Doc
	if f.HasDefault && f.Kind != Object {
		if b, err := json.Marshal(f.Default); err == nil && len(b) <= 200 {
			doc = strings.TrimSpace(doc + "\n\nDefault: `" + string(b) + "`.")
		}
	}
	if f.Deprecated != "" {
		doc = strings.TrimSpace(doc + "\n\nDeprecated: " + f.Deprecated)
	}
	return doc
}

var toDictType = startype.Sig("() -> dict[str, Any]", nil)

func joinValuesPath(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// fieldOrder returns the fields of an object schema in declaration
// order, then any others sorted.
func fieldOrder(s *Schema) []string {
	out := make([]string, 0, len(s.Fields))
	seen := map[string]bool{}
	for _, k := range s.FieldOrder {
		if _, ok := s.Fields[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	var rest []string
	for k := range s.Fields {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// StarlarkType returns the type of the values object.
func (s *Struct) StarlarkType() st.Type {
	if s.schema == nil {
		return st.Any
	}
	return valueType(s.schema, strings.TrimPrefix(s.path, "."), &namer{used: map[string]bool{}})
}

// InputTypeOf returns the type of the values passed to a render of the
// package whose values root schema is s (t.render(values = ...),
// ctx.deps.x.render(values = ...)): a dict shape named ValuesDict whose
// keys are optional, since such values are a layer merged with the
// package's defaults. A render also accepts any other mapping (see
// RenderValuesType).
func InputTypeOf(s *Schema) st.Type {
	c := cell(s)
	c.inputOnce.Do(func() { c.input = shapeInput(s, "", map[string]bool{}) })
	return c.input
}

// RenderValuesType is the type of the values argument of a render of the
// package with values root schema s: its ValuesDict, so that dict
// literals are checked against the schema, or any mapping with string
// keys (checked when it is applied), or None.
func RenderValuesType(s *Schema) st.Type {
	if s == nil {
		return st.Union(st.Mapping(st.Str, st.Any), st.None)
	}
	return st.Union(InputTypeOf(s), st.Mapping(st.Str, st.Any), st.None)
}

// inputType returns the type of the values of schema node s in a values
// layer. An object's dict literals are checked against its dict shape,
// but other mappings are accepted too, as at the top level (see
// RenderValuesType): values are validated when they are applied.
func inputType(s *Schema, path string, used map[string]bool) st.Type {
	t := shapeInput(s, path, used)
	switch t.(type) {
	case *st.DictShape:
		return st.Union(t, st.Mapping(st.Str, st.Any))
	}
	return t
}

// shapeInput is inputType without the alternative of any mapping.
func shapeInput(s *Schema, path string, used map[string]bool) st.Type {
	switch s.Kind {
	case List:
		return st.Sequence(inputType(s.Items, path+"[]", used))
	case Map:
		return st.Mapping(st.Str, st.Union(inputType(s.Items, path+".*", used), st.None))
	case Object:
		name := "Values" + camel(path) + "Dict"
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("Values%s%dDict", camel(path), i)
		}
		used[name] = true
		shape := st.NewDictShape(name)
		if path == "" {
			shape.SetDoc("Values for a render of the package: a layer over its defaults.")
		} else {
			shape.SetDoc(s.Doc)
		}
		allIdents := true
		for k := range s.Fields {
			allIdents = allIdents && st.IsIdentifier(k)
		}
		for _, k := range fieldOrder(s) {
			f := s.Fields[k]
			doc := f.Doc
			if !allIdents {
				// Interface files declare such a shape in the functional
				// form of TypedDict, which has no docs for its keys.
				doc = ""
			}
			shape.AddKey(st.ShapeKey{Name: k, Type: st.Union(inputType(f, joinValuesPath(path, k), used), st.None), Doc: doc})
		}
		return shape
	case OneOf:
		ts := make([]st.Type, len(s.Alternatives))
		for i, a := range s.Alternatives {
			ts[i] = inputType(a, path, used)
		}
		return st.Union(ts...)
	case K8s:
		return valueType(s, path, &namer{used: map[string]bool{}})
	}
	return valueType(s, path, &namer{used: map[string]bool{}})
}

// ValuesConstructor is the type constructor named Values: Values is
// values, the type of ctx.values, and Values["image.tag"] the type of a
// value in it (not None: an optional value's annotation adds | None).
// "[]" selects list items and map values ("hosts[]"). Where the values
// type isn't known (Any: libraries, a schema file while it runs), every
// path is Any.
func ValuesConstructor(values st.Type) st.Constructor {
	if r, ok := values.(*st.Record); ok {
		return r
	}
	return anyValues{}
}

type anyValues struct{}

func (anyValues) String() string { return "Values" }

func (anyValues) Apply(args []st.Term) (st.Type, error) {
	switch len(args) {
	case 0:
		return st.Any, nil
	case 1:
		if _, ok := args[0].(st.StringTerm); ok {
			return st.Any, nil
		}
	}
	return nil, fmt.Errorf(`Values takes no type arguments but a values path, as in Values["image.tag"]`)
}

// ObjectOptions are the keyword arguments of s.object() that are options,
// not fields (when their value isn't a schema).
func ObjectOptions() []string {
	return []string{"additional", "default", "optional", "doc", "deprecated", "sensitive", "examples"}
}
