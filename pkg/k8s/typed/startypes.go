package typed

// The static types of typed objects, for go.starlark.net/types.
//
// Each object schema has an ObjectType, named like its constructor
// (Deployment, Container, or a path for the anonymous schemas of CRDs:
// ServiceMonitor.spec.endpoints[]). Reading a field gives its type; the
// fields of lists and maps have list and dict types whose elements are
// converted on assignment.
//
// Objects are converted on assignment, so an object type also accepts
// dicts, other mappings and structs, whose fields are checked when they
// are converted, at run time. It doesn't accept other object types. A
// field read gives the field's type, not None, although an unset field
// reads as None: the type system has one type per field for reading and
// assigning, and None-checking every step of obj.spec.template would make
// typed code unusable.

import (
	"slices"
	"sort"
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/startype"
)

// typeCache holds a converter's static types, which must be canonical.
type typeCache struct {
	mu      sync.Mutex
	objects map[*types.TypeDef]*ObjectType
	lists   map[st.Type]*ListType
	maps    map[st.Type]*MapType
}

func (c *Converter) cache() *typeCache {
	c.typesOnce.Do(func() {
		c.types = &typeCache{
			objects: map[*types.TypeDef]*ObjectType{},
			lists:   map[st.Type]*ListType{},
			maps:    map[st.Type]*MapType{},
		}
	})
	return c.types
}

// ObjectType returns the static type of objects of schema def. name is
// used for the first type of def (a type is named once).
func (c *Converter) ObjectType(def *types.TypeDef, name string) *ObjectType {
	return c.objectType(def, name, nil, "")
}

func (c *Converter) objectType(def *types.TypeDef, name string, parent *ObjectType, path string) *ObjectType {
	tc := c.cache()
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if t, ok := tc.objects[def]; ok {
		return t
	}
	if def.Name != "" {
		name = def.Name
	}
	if name == "" {
		name = "object"
	}
	t := &ObjectType{conv: c, def: def, name: name, key: objectKey(def, name)}
	if def.Name == "" && def.GVK == nil && parent != nil {
		t.root, t.path = parent.Root(), joinPath(parent.path, path)
	} else {
		t.root = t
	}
	tc.objects[def] = t
	return t
}

func joinPath(a, b string) string {
	if a == "" || strings.HasPrefix(b, "[") {
		return a + b
	}
	return a + "." + b
}

// Root returns the named type this type is part of (itself if it is
// named), and Path the field path from it.
func (t *ObjectType) Root() *ObjectType {
	if t.root == nil {
		return t
	}
	return t.root
}

// Path is the field path of the type from Root ("" for named types).
func (t *ObjectType) Path() string { return t.path }

// objectKey identifies a schema across converters: each evaluator (and
// so each t.render() of a test) has its own converter, CRD type
// definitions and types, but a Deployment is a Deployment.
func objectKey(def *types.TypeDef, name string) string {
	switch {
	case def.GVK != nil:
		return def.GVK.String()
	case def.Module != "":
		return def.Module + "." + def.Name
	}
	return "." + name // a nested schema of a CRD, by path
}

func (c *Converter) listType(elem st.Type) *ListType {
	tc := c.cache()
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if t, ok := tc.lists[elem]; ok {
		return t
	}
	t := &ListType{elem: elem, list: st.List(elem)}
	tc.lists[elem] = t
	return t
}

func (c *Converter) mapType(elem st.Type) *MapType {
	tc := c.cache()
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if t, ok := tc.maps[elem]; ok {
		return t
	}
	t := &MapType{elem: elem, dict: st.Dict(st.Str, elem)}
	tc.maps[elem] = t
	return t
}

var (
	numberType   = st.Union(st.Int, st.Float)
	intOrStr     = st.Union(st.Int, st.Str)
	quantityType = st.Union(st.Str, st.Int, st.Float, quantity.Type)
)

// FieldType returns the static type of a value of field schema f. name
// names the anonymous object schemas in it.
func (c *Converter) FieldType(f *types.Field, name string) st.Type {
	return c.fieldType(f, name, nil, "")
}

// fieldType is FieldType for field path of object type parent.
func (c *Converter) fieldType(f *types.Field, name string, parent *ObjectType, path string) st.Type {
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
		return c.listType(c.fieldType(f.Items, name+"[]", parent, path+"[]"))
	case types.KindMap:
		if f.Items == nil {
			return st.Dict(st.Str, st.Any)
		}
		return c.mapType(c.fieldType(f.Items, name+"[]", parent, path+"[]"))
	case types.KindObject:
		if def := c.Bundle.Type(f); def != nil {
			return c.objectType(def, name, parent, path)
		}
	}
	return st.Any
}

// ObjectType is the static type of the typed objects of one schema.
type ObjectType struct {
	st.Base
	conv *Converter
	def  *types.TypeDef
	name string
	key  string
	// root is the named type (a kind or an @k8s type) this one is part of,
	// and path the field path from it ("spec.endpoints[]"; "" for root).
	root *ObjectType
	path string

	once  sync.Once
	ctor  *ConstructorType
	kctor *ConstructorType
	tctor st.Constructor
}

var (
	_ st.HasFields         = (*ObjectType)(nil)
	_ st.HasSetField       = (*ObjectType)(nil)
	_ st.HasSetIndex       = (*ObjectType)(nil)
	_ st.HasConstIndex     = (*ObjectType)(nil)
	_ st.HasSupertypes     = (*ObjectType)(nil)
	_ st.HasAssignableFrom = (*ObjectType)(nil)
	_ startype.Fielded     = (*ObjectType)(nil)
)

// Def returns the object schema.
func (t *ObjectType) Def() *types.TypeDef { return t.def }

func (t *ObjectType) String() string { return t.name }

// objectMethodTypes are the types of the object methods (object.go).
var objectMethodTypes = map[string]func(self st.Type) st.Type{
	"to_dict": func(st.Type) st.Type { return startype.Sig("() -> dict[str, Any]", nil) },
	"copy":    func(self st.Type) st.Type { return st.NewCallable(nil, nil, 0, 0, nil, nil, nil, self) },
	"get":     func(st.Type) st.Type { return startype.Sig("(name: str, default: Any = ..., /) -> Any", nil) },
	"merge":   func(st.Type) st.Type { return startype.Sig("(patch: Mapping[str, Any], /) -> None", nil) },
}

func (t *ObjectType) Field(name string, _ st.Context) st.Type {
	if f, ok := t.def.Fields[name]; ok {
		return t.conv.fieldType(f, t.name+"."+name, t, name)
	}
	if m, ok := objectMethodTypes[name]; ok {
		return m(t)
	}
	if t.def.Open {
		return st.Any
	}
	return nil
}

// FieldNames lists the fields, then the methods that no field hides.
func (t *ObjectType) FieldNames() []string {
	names := make([]string, 0, len(t.def.Fields)+len(objectMethodTypes))
	for k := range t.def.Fields {
		names = append(names, k)
	}
	for k := range objectMethodTypes {
		if _, isField := t.def.Fields[k]; !isField {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

func (t *ObjectType) SetFieldable() bool { return true }
func (t *ObjectType) SetIndexable() bool { return true }

// IndexType gives obj["field"] the field's type. Unknown keys are errors,
// unless the schema accepts unknown fields.
func (t *ObjectType) IndexType(key string, _ st.Context) (st.Type, bool) {
	if f, ok := t.def.Fields[key]; ok {
		return t.conv.fieldType(f, t.name+"."+key, t, key), true
	}
	return nil, !t.def.Open
}

// objectMapping is the collection view of objects: "f" in obj, for loops,
// dict(obj). The values are of no one type: object, not Any, so that an
// object type doesn't accept another object type through it (see
// AssignableFrom).
var objectMapping = st.Mapping(st.Str, st.Object)

func (t *ObjectType) Supertypes(st.Context) []st.Type { return []st.Type{objectMapping} }

// AssignableFrom accepts the same schema's type from other converters
// (objectKey), and what Convert converts into an object: mappings with
// string keys (but not other kinds of objects) and structs.
func (t *ObjectType) AssignableFrom(t2 st.Type, ctx st.Context) bool {
	switch t2 := t2.(type) {
	case *st.StructType:
		return true
	case *ObjectType:
		return t2.key == t.key
	}
	if k, v, ok := st.MappingTypes(t2); ok {
		return v != st.Object && st.AssignableFrom(st.Str, k, ctx)
	}
	return false
}

// Constructor returns the type of the object's constructor.
func (t *ObjectType) Constructor() *ConstructorType {
	t.init()
	return t.ctor
}

// TypeConstructor makes the type usable in annotations (-> Container).
func (t *ObjectType) TypeConstructor() st.Constructor {
	t.init()
	return t.tctor
}

func (t *ObjectType) init() {
	t.once.Do(func() {
		t.tctor = st.WrapType(t.name, t)
		t.ctor = &ConstructorType{obj: t}
		t.kctor = &ConstructorType{obj: t, kind: true}
	})
}

// signature is the constructor's callable type: every field is an
// optional keyword argument, which may be None (unset).
func (t *ObjectType) signature() *st.GeneralCallable {
	names := make([]string, 0, len(t.def.Fields))
	for k := range t.def.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	ptypes := make([]st.Type, len(names))
	for i, k := range names {
		ptypes[i] = st.Union(t.Field(k, nil), st.None)
	}
	var kwargs st.Type
	if t.def.Open {
		kwargs = st.Any
	}
	return st.NewCallable(names, ptypes, 0, 0, make([]bool, len(names)), nil, kwargs, t)
}

// ConstructorType is the static type of a constructor: callable with the
// object's fields as keyword arguments. CRD kind constructors also have
// type(path).
type ConstructorType struct {
	st.Base
	obj  *ObjectType
	kind bool

	once sync.Once
	sig  *st.GeneralCallable
}

var (
	_ st.HasFields     = (*ConstructorType)(nil)
	_ st.HasSupertypes = (*ConstructorType)(nil)
)

// Object returns the type of the objects the constructor makes.
func (t *ConstructorType) Object() *ObjectType { return t.obj }

func (t *ConstructorType) String() string { return "<constructor " + t.obj.name + ">" }

// Signature is the constructor's callable type.
func (t *ConstructorType) Signature() *st.GeneralCallable {
	t.once.Do(func() { t.sig = t.obj.signature() })
	return t.sig
}

func (t *ConstructorType) Supertypes(st.Context) []st.Type { return []st.Type{t.Signature()} }

var kindTypeMethod = startype.Sig("(path: str, /) -> Callable", nil)

func (t *ConstructorType) Field(name string, _ st.Context) st.Type {
	if t.kind && name == "type" {
		return kindTypeMethod
	}
	return nil
}

func (t *ConstructorType) FieldNames() []string {
	if t.kind {
		return []string{"type"}
	}
	return nil
}

// kindConstructor is the type of a CRD kind constructor.
func (t *ObjectType) kindConstructor() *ConstructorType {
	t.init()
	return t.kctor
}

// ListType is the static type of a list field. It is list[T], but it
// accepts any sequence whose elements convert to T, since assignment
// copies (docs/04 "Assignment copies").
type ListType struct {
	st.Base
	elem st.Type
	list *st.ListType
}

var (
	_ st.HasFields         = (*ListType)(nil)
	_ st.HasSupertypes     = (*ListType)(nil)
	_ st.HasAssignableFrom = (*ListType)(nil)
	_ st.HasBinary         = (*ListType)(nil)
	_ st.HasComparable     = (*ListType)(nil)
	_ st.HasSetIndex       = (*ListType)(nil)
	_ startype.Fielded     = (*ListType)(nil)
)

// Elem returns the element type.
func (t *ListType) Elem() st.Type { return t.elem }

func (t *ListType) String() string                            { return t.list.String() }
func (t *ListType) Supertypes(st.Context) []st.Type           { return []st.Type{t.list} }
func (t *ListType) Field(name string, ctx st.Context) st.Type { return st.Field(t.list, name, ctx) }
func (t *ListType) FieldNames() []string                      { return slices.Clone(listMethods) }
func (t *ListType) SetIndexable() bool                        { return true }

func (t *ListType) Binary(op syntax.Token, that st.Type, thisLeft bool) st.Type {
	return t.list.Binary(op, that, thisLeft)
}

func (t *ListType) ComparableWith(that st.Type, ctx st.Context) bool {
	return t.list.ComparableWith(that, ctx)
}

func (t *ListType) AssignableFrom(t2 st.Type, ctx st.Context) bool {
	e, ok := st.SequenceElemType(t2)
	return ok && st.AssignableFrom(t.elem, e, ctx)
}

// MapType is the static type of a map field: dict[str, T], accepting any
// mapping with string keys whose values convert to T.
type MapType struct {
	st.Base
	elem st.Type
	dict *st.DictType
}

var (
	_ st.HasFields         = (*MapType)(nil)
	_ st.HasSupertypes     = (*MapType)(nil)
	_ st.HasAssignableFrom = (*MapType)(nil)
	_ st.HasBinary         = (*MapType)(nil)
	_ st.HasSetIndex       = (*MapType)(nil)
	_ startype.Fielded     = (*MapType)(nil)
)

// Elem returns the value type.
func (t *MapType) Elem() st.Type { return t.elem }

func (t *MapType) String() string                            { return t.dict.String() }
func (t *MapType) Supertypes(st.Context) []st.Type           { return []st.Type{t.dict} }
func (t *MapType) Field(name string, ctx st.Context) st.Type { return st.Field(t.dict, name, ctx) }
func (t *MapType) FieldNames() []string                      { return slices.Clone(mapMethods) }
func (t *MapType) SetIndexable() bool                        { return true }

func (t *MapType) Binary(op syntax.Token, that st.Type, thisLeft bool) st.Type {
	return t.dict.Binary(op, that, thisLeft)
}

func (t *MapType) AssignableFrom(t2 st.Type, ctx st.Context) bool {
	k, v, ok := st.MappingTypes(t2)
	return ok && st.AssignableFrom(st.Str, k, ctx) && st.AssignableFrom(t.elem, v, ctx)
}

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

// StarlarkType returns the object's type.
func (o *Object) StarlarkType() st.Type { return o.conv.ObjectType(o.def, o.typeName) }

// StarlarkType returns the list's type.
func (l *List) StarlarkType() st.Type {
	return l.conv.FieldType(&types.Field{Kind: types.KindArray, Items: l.item}, l.path)
}

// StarlarkType returns the map's type.
func (m *Map) StarlarkType() st.Type {
	return m.conv.FieldType(&types.Field{Kind: types.KindMap, Items: m.item}, m.path)
}

// Constructor is an @k8s constructor (or a CRD sub-type constructor from
// Kind.type(path)): a built-in function that is also a type, so that
// `-> Container` works in annotations.
type Constructor struct {
	*starlark.Builtin
	typ *ObjectType
}

// StarlarkType is the constructor's callable type.
func (c *Constructor) StarlarkType() st.Type { return c.typ.Constructor() }

// TypeConstructor makes the constructor's name a type.
func (c *Constructor) TypeConstructor() st.Constructor { return c.typ.TypeConstructor() }

// ObjectType returns the type of the objects the constructor makes.
func (c *Constructor) ObjectType() *ObjectType { return c.typ }

// StarlarkType is the kind constructor's type.
func (k *KindConstructor) StarlarkType() st.Type {
	return k.conv.ObjectType(k.def, k.name).kindConstructor()
}

// TypeConstructor makes the kind name a type.
func (k *KindConstructor) TypeConstructor() st.Constructor {
	return k.conv.ObjectType(k.def, k.name).TypeConstructor()
}
