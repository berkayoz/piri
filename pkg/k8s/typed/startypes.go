package typed

// The static types of typed objects, for go.starlark.net/types.
//
// Each object schema has a record type (types.Record), named like its
// constructor (Deployment, Container), or for the anonymous schemas of
// CRDs by their kind and field path (ServiceMonitorSpecEndpoints for
// ServiceMonitor["spec.endpoints[]"]). Reading a field gives its read
// type; a field of a list or map gives list[T] or dict[str, T].
//
// A field accepts more on assignment than it gives on reading (the
// record field's AssignType): values are converted on assignment, so a
// Container field also accepts a ContainerDict (the record's dict-shape
// companion, as strict as a TypedDict), and None, which unsets it. A list
// field accepts any sequence of what converts to its elements, a map field
// any mapping of it. Constructor arguments are the fields' assignment
// types. An object type itself accepts only objects of its schema, so a
// function taking a Container gets one.
//
// A field read gives the field's type, not None, although an unset field
// reads as None: None-checking every step of obj.spec.template would make
// typed code unusable.
//
// Records are compared by identity, so each schema has one record per
// type bundle, shared by every converter: the bundle's named types are
// keyed by definition, and CRD kinds by their contents (each evaluator
// parses its packages' CRDs again).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"

	"go.starlark.net/starlark"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/kubedocs"
	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/startype"
)

var (
	numberType   = st.Union(st.Int, st.Float)
	intOrStr     = st.Union(st.Int, st.Str)
	quantityType = st.Union(st.Str, st.Int, st.Float, quantity.Type)
	anyDict      = st.Dict(st.Str, st.Any)
	// objectMapping is the supertype of objects: "f" in obj, obj["f"],
	// for loops, dict(obj), and the read-only methods of a dict.
	objectMapping = st.Mapping(st.Str, st.Any)
)

// A typeSet holds the records of one type bundle, and of the CRDs whose
// fields refer to it.
type typeSet struct {
	mu      sync.Mutex
	bundle  *types.Bundle
	docs    *types.DocBundle
	defName map[*types.TypeDef]string
	records map[*types.TypeDef]*st.Record
	// crds maps the content key of a CRD kind to its records by path
	// ("" for the kind).
	crds map[string]map[string]*st.Record
}

var (
	typeSetsMu sync.Mutex
	typeSets   = map[*types.Bundle]*typeSet{}
)

func typeSetOf(b *types.Bundle) *typeSet {
	typeSetsMu.Lock()
	defer typeSetsMu.Unlock()
	if ts, ok := typeSets[b]; ok {
		return ts
	}
	ts := &typeSet{
		bundle:  b,
		defName: map[*types.TypeDef]string{},
		records: map[*types.TypeDef]*st.Record{},
		crds:    map[string]map[string]*st.Record{},
	}
	for name, td := range b.Types {
		ts.defName[td] = name
	}
	if minor := minorOf(b.KubeVersion); minor != "" {
		ts.docs, _ = kubedocs.Load(minor)
	}
	typeSets[b] = ts
	return ts
}

// minorOf returns "1.34" for "1.34.2" or "v1.34".
func minorOf(v string) string {
	v = strings.TrimPrefix(v, "v")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return v
	}
	return parts[0] + "." + parts[1]
}

// Record returns the record type of objects of schema def.
func (c *Converter) Record(def *types.TypeDef) *st.Record {
	c.recMu.Lock()
	r := c.recs[def]
	c.recMu.Unlock()
	if r != nil {
		return r
	}
	ts := typeSetOf(c.Bundle)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if _, named := ts.defName[def]; named {
		return (&builder{ts: ts}).named(def)
	}
	if def.GVK != nil {
		key := crdKey(def)
		byPath, ok := ts.crds[key]
		if !ok {
			b := &builder{ts: ts, kind: def.GVK.Kind, byPath: map[string]*st.Record{}, names: map[string]bool{}, source: def.Source}
			b.inline(def, def.GVK.Kind, "", def.Docs)
			byPath = b.byPath
			ts.crds[key] = byPath
		}
		c.register(def, "", byPath)
		return byPath[""]
	}
	// An inline schema that no kind reaches (an s.crd() sub-schema,
	// say): its own record.
	b := &builder{ts: ts, kind: "Object", byPath: map[string]*st.Record{}, names: map[string]bool{}}
	b.inline(def, "Object", "", nil)
	c.register(def, "", b.byPath)
	return b.byPath[""]
}

// register records the records of the inline schemas of def, by path,
// for later lookups by definition.
func (c *Converter) register(def *types.TypeDef, path string, byPath map[string]*st.Record) {
	c.recMu.Lock()
	defer c.recMu.Unlock()
	var walk func(def *types.TypeDef, path string)
	walk = func(def *types.TypeDef, path string) {
		r, ok := byPath[path]
		if !ok || c.recs[def] == r {
			return
		}
		c.recs[def] = r
		for _, name := range sortedFields(def) {
			f := def.Fields[name]
			p := joinPath(path, name)
			for f.Kind == types.KindArray || f.Kind == types.KindMap {
				if f.Items == nil {
					break
				}
				f, p = f.Items, p+"[]"
			}
			if f.Kind == types.KindObject && f.Obj != nil {
				walk(f.Obj, p)
			}
		}
	}
	walk(def, path)
}

// crdKey identifies a CRD kind's schema, docs and source.
func crdKey(def *types.TypeDef) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(def)
	_ = enc.Encode(def.Docs)
	fmt.Fprintf(h, "%s\n", def.Source)
	return hex.EncodeToString(h.Sum(nil))
}

func joinPath(a, b string) string {
	if a == "" || strings.HasPrefix(b, "[") {
		return a + b
	}
	return a + "." + b
}

func sortedFields(def *types.TypeDef) []string {
	names := make([]string, 0, len(def.Fields))
	for k := range def.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// A builder makes the records of a schema and of the schemas it reaches.
// The type set's lock is held.
type builder struct {
	ts *typeSet
	// For the inline schemas of a CRD kind: the kind's name, its records
	// by path, the record names used, and the source of the CRD.
	kind   string
	byPath map[string]*st.Record
	names  map[string]bool
	source string
}

// named returns the record of a named type of the bundle.
func (b *builder) named(def *types.TypeDef) *st.Record {
	if r, ok := b.ts.records[def]; ok {
		return r
	}
	r := st.NewRecord(def.Name)
	b.ts.records[def] = r
	var docs *types.Docs
	if b.ts.docs != nil {
		docs = b.ts.docs.Types[b.ts.defName[def]]
	}
	// Named types refer only to other named types.
	(&builder{ts: b.ts}).fill(r, def, "", docs)
	return r
}

// inline returns the record of an inline schema at path within the CRD
// kind being built, named name (unless that name is taken).
func (b *builder) inline(def *types.TypeDef, name, path string, docs *types.Docs) *st.Record {
	if r, ok := b.byPath[path]; ok {
		return r
	}
	unique := name
	for i := 2; b.names[unique]; i++ {
		unique = fmt.Sprintf("%s%d", name, i)
	}
	b.names[unique] = true
	r := st.NewRecord(unique)
	b.byPath[path] = r
	b.fill(r, def, path, docs)
	return r
}

// objectMethods are the methods of objects (object.go), with their docs.
var objectMethodTypes = []struct {
	name, doc string
	typ       func(self st.Type) st.CallableType
}{
	{"copy", "Returns a deep copy of the object.", func(self st.Type) st.CallableType {
		return st.NewCallable(nil, nil, 0, 0, nil, nil, nil, self)
	}},
	{"merge", "Merges a patch into the object in place: mappings merge field by field, and other values replace.", func(st.Type) st.CallableType {
		return startype.Sig("(patch: Mapping[str, Any], /) -> None", nil)
	}},
	{"to_dict", "Returns the object as a plain dict.", func(st.Type) st.CallableType {
		return startype.Sig("() -> dict[str, Any]", nil)
	}},
}

// fill adds the fields and methods of def to r, and makes its dict shape.
func (b *builder) fill(r *st.Record, def *types.TypeDef, path string, docs *types.Docs) {
	doc := docs.Text()
	if path == "" && b.source != "" {
		doc = joinDoc(doc, b.source)
	}
	r.SetDoc(doc)
	r.SetSupertypes(objectMapping)
	shape := st.NewDictShape(r.Name() + "Dict")
	shape.SetDoc("The dict form of " + r.Name() + ", which converts to one.")
	required := map[string]bool{}
	for _, n := range def.Required {
		required[n] = true
	}
	var keys []st.ShapeKey
	allIdents := true
	for _, name := range sortedFields(def) {
		f := def.Fields[name]
		fdocs := docs.Field(name)
		read := b.fieldType(f, r.Name(), joinPath(path, name), name, fdocs)
		assign := st.Union(inputType(read), st.None)
		if def.GVK != nil && (name == "apiVersion" || name == "kind") {
			v := def.GVK.APIVersion()
			if name == "kind" {
				v = def.GVK.Kind
			}
			read = st.Literal(v)
			assign = read
		}
		fdoc := fdocs.Text()
		if required[name] {
			fdoc = joinDoc(fdoc, "Required.")
		}
		rf := st.RecordField{Name: name, Type: read, Doc: fdoc}
		if assign != read {
			rf.AssignType = assign
		}
		r.AddField(rf)
		keys = append(keys, st.ShapeKey{Name: name, Type: assign, Doc: fdoc})
		if !st.IsIdentifier(name) {
			allIdents = false
		}
	}
	for _, k := range keys {
		if !allIdents {
			// Interface files declare such a shape in the functional
			// form of TypedDict, which has no docs for its keys.
			k.Doc = ""
		}
		shape.AddKey(k)
	}
	for _, m := range objectMethodTypes {
		if _, isField := def.Fields[m.name]; isField {
			continue
		}
		r.AddField(st.RecordField{
			Name:   m.name,
			Type:   st.Document(m.typ(r), st.CallableDoc{Name: m.name, Doc: m.doc}),
			Doc:    m.doc,
			Method: true,
		})
	}
	r.SetDictShape(shape)
}

func joinDoc(a, b string) string {
	if a == "" {
		return b
	}
	return a + "\n\n" + b
}

// fieldType returns the read type of a value of field schema f, at path
// within the record named owner (field is the field's name).
func (b *builder) fieldType(f *types.Field, owner, path, field string, docs *types.Docs) st.Type {
	switch f.Kind {
	case types.KindString:
		return st.Str
	case types.KindInteger:
		return st.Int
	case types.KindNumber:
		return numberType
	case types.KindBoolean:
		return st.Bool
	case types.KindIntOrString:
		return intOrStr
	case types.KindQuantity:
		return quantityType
	case types.KindArray:
		if f.Items == nil {
			return st.List(st.Any)
		}
		return st.List(b.fieldType(f.Items, owner, path+"[]", field, docs))
	case types.KindMap:
		if f.Items == nil {
			return anyDict
		}
		return st.Dict(st.Str, b.fieldType(f.Items, owner, path+"[]", field, docs))
	case types.KindObject:
		def := b.ts.bundle.Type(f)
		switch {
		case def == nil:
		case len(def.Fields) == 0 && def.Open:
			return anyDict
		case b.ts.defName[def] != "":
			return b.named(def)
		case b.byPath != nil:
			return b.inline(def, b.kind+camelPath(path), path, docs)
		}
	}
	return st.Any
}

// camelPath names a path within a kind: "spec.endpoints[]" is
// SpecEndpoints.
func camelPath(path string) string {
	var sb strings.Builder
	upper := true
	for _, r := range path {
		switch {
		case r == '.' || r == '[' || r == ']' || r == '-' || r == '_' || r == '$' || r == '@' || r == '/':
			upper = true
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if upper {
				r = unicode.ToUpper(r)
				upper = false
			}
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// inputType returns what converts to a value of read type t: for a
// record, the record or its dict shape; for list[T], a sequence of what
// converts to T; for dict[str, T], a mapping to it (or to None, which
// leaves a key out).
func inputType(t st.Type) st.Type {
	switch t := t.(type) {
	case *st.Record:
		if s := t.DictShape(); s != nil {
			return st.Union(t, s)
		}
	case *st.ListType:
		if t.ElemType() == st.Any {
			return st.Sequence(st.Any)
		}
		return st.Sequence(inputType(t.ElemType()))
	case *st.DictType:
		if t.ValueType() == st.Any {
			return st.Mapping(st.Str, st.Any)
		}
		return st.Mapping(st.Str, st.Union(inputType(t.ValueType()), st.None))
	}
	return t
}

// FieldType returns the static type of a value of field schema f, whose
// object schemas (if inline) were reached from a record of this
// converter.
func (c *Converter) FieldType(f *types.Field) st.Type {
	switch f.Kind {
	case types.KindArray, types.KindMap:
		if f.Items == nil {
			break
		}
		elem := c.FieldType(f.Items)
		if f.Kind == types.KindArray {
			return st.List(elem)
		}
		return st.Dict(st.Str, elem)
	case types.KindObject:
		def := c.Bundle.Type(f)
		if def == nil {
			return st.Any
		}
		if len(def.Fields) == 0 && def.Open {
			return anyDict
		}
		return c.Record(def)
	}
	ts := typeSetOf(c.Bundle)
	return (&builder{ts: ts}).fieldType(f, "", "", "", nil)
}

// InputType returns what a field of read type t accepts on assignment,
// besides None.
func InputType(t st.Type) st.Type { return inputType(t) }

// kindClass is the static type of a CRD kind constructor: the record's
// constructor, with the method type(path).
type kindClass struct {
	st.Base
	r *st.Record
}

var (
	_ st.HasFields     = kindClass{}
	_ st.HasFieldNames = kindClass{}
	_ st.HasSupertypes = kindClass{}
)

var kindTypeMethod = st.Document(startype.Sig("(path: str, /) -> Callable", nil), st.CallableDoc{
	Name: "type",
	Doc:  `Returns the constructor of the nested object at a field path, such as "spec.endpoints[]" ("[]" selects list items and map values).`,
})

func (k kindClass) String() string                  { return "type[" + k.r.Name() + "]" }
func (k kindClass) Supertypes(st.Context) []st.Type { return []st.Type{k.r.ConstructorType()} }
func (k kindClass) FieldNames() []string            { return []string{"type"} }
func (k kindClass) Field(name string, _ st.Context) st.Type {
	if name == "type" {
		return kindTypeMethod
	}
	return nil
}

var kindClasses sync.Map // *st.Record -> kindClass

func kindClassOf(r *st.Record) st.Type {
	if k, ok := kindClasses.Load(r); ok {
		return k.(kindClass)
	}
	k, _ := kindClasses.LoadOrStore(r, kindClass{r: r})
	return k.(kindClass)
}

// KindClass returns the static type of the constructor of a CRD kind of
// record type r: its class, with the method type(path).
func KindClass(r *st.Record) st.Type { return kindClassOf(r) }

// Static types of the values.

var (
	_ starlark.TypedValue           = (*Object)(nil)
	_ starlark.TypedValue           = (*List)(nil)
	_ starlark.TypedValue           = (*Map)(nil)
	_ starlark.TypedValue           = (*Constructor)(nil)
	_ starlark.TypeConstructorValue = (*Constructor)(nil)
	_ starlark.TypedValue           = (*KindConstructor)(nil)
	_ starlark.TypeConstructorValue = (*KindConstructor)(nil)
)

// StarlarkType returns the object's record type.
func (o *Object) StarlarkType() st.Type { return o.conv.Record(o.def) }

// StarlarkType returns the list's type.
func (l *List) StarlarkType() st.Type {
	return l.conv.FieldType(&types.Field{Kind: types.KindArray, Items: l.item})
}

// StarlarkType returns the map's type.
func (m *Map) StarlarkType() st.Type {
	return m.conv.FieldType(&types.Field{Kind: types.KindMap, Items: m.item})
}

// Constructor is an @k8s constructor (or a CRD sub-type constructor from
// Kind.type(path)): a built-in function that is also a type, so that
// `-> Container` works in annotations.
type Constructor struct {
	*starlark.Builtin
	typ *st.Record
}

// StarlarkType is the type of the record's name: its class.
func (c *Constructor) StarlarkType() st.Type { return c.typ.Class() }

// TypeConstructor makes the constructor's name a type, and its nested
// types reachable by path: Deployment["spec.template"].
func (c *Constructor) TypeConstructor() st.Constructor { return c.typ }

// Record returns the type of the objects the constructor makes.
func (c *Constructor) Record() *st.Record { return c.typ }

// StarlarkType is the kind constructor's type: callable, with type(path).
func (k *KindConstructor) StarlarkType() st.Type { return kindClassOf(k.conv.Record(k.def)) }

// TypeConstructor makes the kind name a type.
func (k *KindConstructor) TypeConstructor() st.Constructor { return k.conv.Record(k.def) }

// Record returns the kind's record type.
func (k *KindConstructor) Record() *st.Record { return k.conv.Record(k.def) }
