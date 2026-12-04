package lsp

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/syntax"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/schema"
)

// typ is what the analysis knows about a Starlark value. nil means
// unknown.
type typ interface{}

// k8sT is a typed Kubernetes value (an object built by a constructor, or a
// field of one): an object, list, map or scalar, by f.Kind. d holds the
// docs of the value's fields (the named type's docs, or the inline docs of
// the field that holds it).
type k8sT struct {
	f *types.Field
	d *types.Docs
}

// ctorT is a constructor: an @k8s type or an @crd kind.
type ctorT struct {
	f      *types.Field // KindObject, with Ref (@k8s) or Obj (@crd)
	d      *types.Docs
	name   string // "Deployment", or "ServiceMonitor.type(spec.endpoints[])"
	module string // "@k8s//apps/v1"
	crd    *crdInfo
}

// valT is a value of a package's values (ctx.values and below).
type valT struct {
	s     *schema.Schema
	path  []string   // values path: field names, "[]" for list items, "*" for map values
	scope *scopeInfo // the package whose schema it is
}

func (t *valT) child(seg string, s *schema.Schema) *valT {
	p := append(append([]string(nil), t.path...), seg)
	return &valT{s: s, path: p, scope: t.scope}
}

// valsT is a value of one of several parts of the values, such as a
// parameter typed Values["image"] | Values["webhook.image"]. Its fields
// are those every alternative has.
type valsT struct {
	alts []*valT
}

// valsOf returns the values type of alternatives alts.
func valsOf(alts []*valT) typ {
	switch len(alts) {
	case 0:
		return nil
	case 1:
		return alts[0]
	}
	return &valsT{alts: alts}
}

// each applies f to every alternative of t: the values type of the
// results, or nil unless every result is a value.
func (t *valsT) each(f func(*valT) typ) typ {
	out := make([]*valT, 0, len(t.alts))
	for _, v := range t.alts {
		r, ok := f(v).(*valT)
		if !ok {
			return nil
		}
		out = append(out, r)
	}
	return valsOf(out)
}

// valueAlts returns the alternatives of a values type.
func valueAlts(t typ) []*valT {
	switch t := t.(type) {
	case *valT:
		return []*valT{t}
	case *valsT:
		return t.alts
	}
	return nil
}

// structT is a struct with documented members (ctx, json, s, ...).
type structT struct {
	name, doc string
	members   []*member
}

type member struct {
	name, doc string
	t         typ
}

func (s *structT) member(name string) *member {
	for _, m := range s.members {
		if m.name == name {
			return m
		}
	}
	return nil
}

// funcT is a function: a def in a Starlark file or a built-in.
type funcT struct {
	name, sig, doc string
	params         []param
	ret            typ
	// Starlark defs.
	def  *syntax.DefStmt
	file *starFile
}

type param struct {
	name, doc string
	t         typ // expected type of the argument, if known
}

// basicT is a value of a Starlark built-in type.
type basicT struct{ name string }

// Attribute access.

// item is a completion candidate or a hover subject.
type item struct {
	name, detail, doc string
	// read and accepts are the checker's types of a Kubernetes field:
	// read gives read, assignment accepts accepts (fieldTypes).
	read, accepts string
	kind          int
	sort          string
	t             typ
	deprecated    bool
}

// attrs lists the attributes of a value of type t.
func (a *analysis) attrs(t typ) []item {
	var out []item
	switch t := t.(type) {
	case *k8sT:
		switch t.f.Kind {
		case types.KindObject:
			out = a.k8sFields(t, false, false)
			for _, m := range []string{"to_dict", "copy", "merge"} {
				out = append(out, item{name: m, kind: kindMethod, sort: "2", doc: objectMethodDocs[m]})
			}
		case types.KindArray:
			out = methodItems("list")
		case types.KindMap:
			out = methodItems("dict")
		case types.KindString:
			out = methodItems("string")
		}
	case *ctorT:
		if t.crd != nil {
			out = append(out, item{name: "type", kind: kindMethod, doc: "`" + t.name + ".type(path)` returns the constructor of the nested object at a field path; `[]` selects list items or map values (`\"spec.endpoints[]\"`)."})
		}
	case *valT:
		switch t.s.Kind {
		case schema.Object:
			for _, name := range sortedFields(t.s) {
				f := t.s.Fields[name]
				out = append(out, item{name: name, detail: schemaType(f), doc: valueDoc(f), kind: kindField, t: t.child(name, f), deprecated: f.Deprecated != ""})
			}
			out = append(out,
				item{name: "get", kind: kindMethod, sort: "2", doc: "`get(key, default = None)`: the field, or default when it is None."},
				item{name: "to_dict", kind: kindMethod, sort: "2", doc: "A plain, unfrozen dict of the values."})
		case schema.Map, schema.K8s, schema.Any:
			out = methodItems("dict")
		case schema.List:
			out = methodItems("list")
		case schema.String:
			out = methodItems("string")
		}
	case *valsT:
		// The first alternative's fields that every alternative has.
		for _, it := range a.attrs(t.alts[0]) {
			if it.kind == kindField {
				if it.t = a.attr(t, it.name); it.t == nil {
					continue
				}
			}
			out = append(out, it)
		}
	case *structT:
		for _, m := range t.members {
			it := item{name: m.name, doc: m.doc, kind: kindProperty, t: m.t}
			switch mt := m.t.(type) {
			case *funcT:
				it.kind, it.detail, it.doc = kindFunction, mt.sig, mt.doc
			case *structT:
				it.kind = kindModule
			case *valT:
				it.detail = "values"
			case *basicT:
				it.detail = mt.name
			}
			out = append(out, it)
		}
	case *basicT:
		out = methodItems(t.name)
	}
	return out
}

var objectMethodDocs = map[string]string{
	"to_dict": "`to_dict()`: a plain dict of the object.",
	"copy":    "`copy()`: a deep, unfrozen copy.",
	"merge":   "`merge(dict)`: merges a dict into the object recursively, with the same validation.",
}

func methodItems(typeName string) []item {
	var out []item
	for _, m := range methods(typeName) {
		out = append(out, item{name: m, kind: kindMethod, detail: typeName + "." + m + "()"})
	}
	return out
}

// attr returns the type of attribute name of t.
func (a *analysis) attr(t typ, name string) typ {
	switch t := t.(type) {
	case *k8sT:
		if t.f.Kind == types.KindObject {
			c, _ := a.k8sChild(t, name)
			if c != nil {
				return c
			}
		}
		if name == "copy" || name == "merge" || name == "to_dict" {
			return &funcT{name: name, doc: objectMethodDocs[name], ret: t}
		}
	case *valT:
		if t.s.Kind == schema.Object {
			if f := t.s.Fields[name]; f != nil {
				return t.child(name, f)
			}
		}
	case *valsT:
		return t.each(func(v *valT) typ { return a.attr(v, name) })
	case *structT:
		if m := t.member(name); m != nil {
			return m.t
		}
	case *ctorT:
		if name == "type" && t.crd != nil {
			return &funcT{name: t.name + ".type", sig: t.name + ".type(path)", doc: "Constructor of the nested object at a field path.", ret: t}
		}
	}
	return nil
}

// index returns the type of t[key]; key is "" when it isn't a string literal.
func (a *analysis) index(t typ, key string) typ {
	switch t := t.(type) {
	case *k8sT:
		switch t.f.Kind {
		case types.KindArray, types.KindMap:
			return &k8sT{f: t.f.Items, d: a.k8sDocs(t.f.Items, t.d)}
		case types.KindObject:
			if key != "" {
				c, _ := a.k8sChild(t, key)
				return c
			}
		}
	case *valT:
		switch t.s.Kind {
		case schema.List:
			return t.child("[]", t.s.Items)
		case schema.Map:
			return t.child("*", t.s.Items)
		case schema.Object:
			if f := t.s.Fields[key]; f != nil {
				return t.child(key, f)
			}
		case schema.K8s:
			k := &k8sT{f: t.s.K8sField, d: a.k8sDocs(t.s.K8sField, nil)}
			if key != "" {
				c, _ := a.k8sChild(k, key)
				return c
			}
		}
	case *valsT:
		return t.each(func(v *valT) typ { return a.index(v, key) })
	}
	return nil
}

// elem returns the type of the elements of a list type (for loops,
// list literals).
func (a *analysis) elem(t typ) typ {
	switch t := t.(type) {
	case *k8sT:
		if t.f.Kind == types.KindArray {
			return &k8sT{f: t.f.Items, d: a.k8sDocs(t.f.Items, t.d)}
		}
	case *valT:
		if t.s.Kind == schema.List {
			return t.child("[]", t.s.Items)
		}
	case *valsT:
		return t.each(func(v *valT) typ { return a.elem(v) })
	}
	return nil
}

// subCtor resolves Kind.type("path") of a CRD kind constructor.
func (a *analysis) subCtor(ct *ctorT, c *syntax.CallExpr) typ {
	if len(c.Args) != 1 {
		return nil
	}
	lit, ok := c.Args[0].(*syntax.Literal)
	if !ok {
		return nil
	}
	path, _ := lit.Value.(string)
	k := &k8sT{f: ct.f, d: ct.d}
	for _, seg := range strings.Split(path, ".") {
		name := strings.TrimRight(seg, "[]")
		items := (len(seg) - len(name)) / 2
		c, _ := a.k8sChild(k, name)
		if c == nil {
			return nil
		}
		k = c
		for range items {
			if k.f.Kind != types.KindArray && k.f.Kind != types.KindMap {
				return nil
			}
			k = &k8sT{f: k.f.Items, d: a.k8sDocs(k.f.Items, k.d)}
		}
	}
	if k.f.Kind != types.KindObject {
		return nil
	}
	return &ctorT{f: k.f, d: k.d, name: ct.name + ".type(" + path + ")", module: ct.module, crd: ct.crd}
}

// Keyword arguments and dict keys.

// kwargs lists the keyword arguments of a callable.
func (a *analysis) kwargs(t typ) []item {
	switch t := t.(type) {
	case *ctorT:
		return a.k8sFields(&k8sT{f: t.f, d: t.d}, true, true)
	case *funcT:
		var out []item
		for _, p := range t.params {
			out = append(out, item{name: p.name, doc: p.doc, kind: kindVariable, t: p.t})
		}
		return out
	}
	return nil
}

// kwargType is the expected type of keyword argument name of t.
func (a *analysis) kwargType(t typ, name string) (typ, item) {
	for _, it := range a.kwargs(t) {
		if it.name == name {
			return it.t, it
		}
	}
	return nil, item{}
}

// keys lists the keys a dict literal of expected type t may have.
func (a *analysis) keys(t typ) []item {
	switch t := t.(type) {
	case *k8sT:
		if t.f.Kind == types.KindObject {
			return a.k8sFields(t, false, true)
		}
	case *valT:
		switch t.s.Kind {
		case schema.Object:
			return a.attrs(t)[:len(t.s.Fields)]
		case schema.K8s:
			return a.keys(&k8sT{f: t.s.K8sField, d: a.k8sDocs(t.s.K8sField, nil)})
		}
	}
	return nil
}

// keyType is the expected type of the value at key of a dict of type t.
func (a *analysis) keyType(t typ, key string) (typ, item) {
	for _, it := range a.keys(t) {
		if it.name == key {
			return it.t, it
		}
	}
	switch t := t.(type) {
	case *k8sT:
		if t.f.Kind == types.KindMap {
			return &k8sT{f: t.f.Items, d: a.k8sDocs(t.f.Items, t.d)}, item{}
		}
	case *valT:
		if t.s.Kind == schema.Map {
			return t.child("*", t.s.Items), item{}
		}
	}
	return nil, item{}
}

// Kubernetes types.

// k8sDocs returns the docs for descending into a value of field f: the
// named type's docs, else the inline docs of the field.
func (a *analysis) k8sDocs(f *types.Field, inline *types.Docs) *types.Docs {
	if f == nil || a.m == nil || a.m.docs == nil {
		return inline
	}
	if f.Ref != "" {
		return a.m.docs.Types[f.Ref]
	}
	// s.k8s holds a bundle type inline.
	if name, ok := a.m.defName[f.Obj]; ok && f.Obj != nil {
		return a.m.docs.Types[name]
	}
	return inline
}

// objDef returns the object type of an object field.
func (a *analysis) objDef(f *types.Field) *types.TypeDef {
	if f.Obj != nil {
		return f.Obj
	}
	if a.m == nil || a.m.bundle == nil {
		return nil
	}
	return a.m.bundle.Types[f.Ref]
}

// k8sChild returns field name of object t and its docs.
func (a *analysis) k8sChild(t *k8sT, name string) (*k8sT, *types.Docs) {
	td := a.objDef(t.f)
	if td == nil {
		return nil, nil
	}
	f := td.Fields[name]
	if f == nil {
		return nil, nil
	}
	fd := t.d.Field(name)
	return &k8sT{f: f, d: a.k8sDocs(f, fd)}, fd
}

// k8sFields lists the fields of object t. For constructors, apiVersion
// and kind are left out (they are set automatically). The detail is the
// type a field accepts where values are given (write: keyword arguments,
// dict keys), and its type otherwise.
func (a *analysis) k8sFields(t *k8sT, ctor, write bool) []item {
	td := a.objDef(t.f)
	if td == nil {
		return nil
	}
	required := map[string]bool{}
	for _, r := range td.Required {
		required[r] = true
	}
	var out []item
	for _, name := range sortedKeys(td.Fields) {
		if td.GVK != nil && (name == "apiVersion" || name == "kind") && ctor {
			continue
		}
		f := td.Fields[name]
		fd := t.d.Field(name)
		c := &k8sT{f: f, d: a.k8sDocs(f, fd)}
		it := item{name: name, detail: a.fieldType(f), doc: a.fieldDoc(f, fd, required[name]), kind: kindField, t: c, sort: "0"}
		if it.read, it.accepts = a.fieldTypes(td, name); write && it.accepts != "" {
			it.detail = it.accepts
		} else if it.read != "" {
			it.detail = it.read
		}
		if required[name] {
			it.detail += " (required)"
		}
		if name == "status" && td.GVK != nil {
			it.sort = "1" // set by the cluster
		}
		it.deprecated = isDeprecated(fd)
		out = append(out, it)
	}
	return out
}

func isDeprecated(d *types.Docs) bool {
	if d == nil {
		return false
	}
	l := strings.ToLower(d.Doc)
	return strings.HasPrefix(l, "deprecated") || strings.Contains(l, "deprecated:")
}

// fieldTypes names the checker's types of field name of object schema
// parent: the type it reads as (Probe) and what assignment accepts
// (Probe | Mapping[str, Any] | None). It returns "" if the checker's
// object type isn't known (an anonymous schema not reached from a kind).
func (a *analysis) fieldTypes(parent *types.TypeDef, name string) (read, accepts string) {
	conv := a.k8sConv()
	if conv == nil {
		return "", ""
	}
	var obj *typed.ObjectType
	switch {
	case parent.Name != "":
		obj = conv.ObjectType(parent, parent.Name)
	case parent.GVK != nil:
		obj = conv.ObjectType(parent, parent.GVK.Kind)
	default:
		obj = conv.KnownObjectType(parent)
	}
	if obj == nil {
		return "", ""
	}
	r, w := obj.Field(name, nil), obj.SetFieldType(name, nil)
	if r == nil || w == nil {
		return "", ""
	}
	return r.String(), w.String()
}

// k8sConv returns the model's converter, which names the checker's
// types of Kubernetes fields. The fields of CRD kinds are typed first, so
// that their anonymous schemas are named by path, as the checker names
// them (ServiceMonitor["spec.endpoints[]"]).
func (a *analysis) k8sConv() *typed.Converter {
	if a.m == nil || a.m.bundle == nil {
		return nil
	}
	a.m.convOnce.Do(func() {
		conv := typed.NewConverter(a.m.bundle)
		seen := map[st.Type]bool{}
		var walk func(t st.Type)
		walk = func(t st.Type) {
			if seen[t] {
				return
			}
			seen[t] = true
			switch t := t.(type) {
			case *typed.ObjectType:
				for _, n := range sortedKeys(t.Def().Fields) {
					walk(t.Field(n, nil))
				}
			case *typed.ListType:
				walk(t.Elem())
			case *typed.MapType:
				walk(t.Elem())
			}
		}
		for _, sc := range a.allScopes() {
			if sc.crdTypes == nil {
				continue
			}
			for _, mod := range sc.crdTypes.Modules() {
				defs := sc.crdTypes.Module(mod)
				for _, kind := range sortedKeys(defs) {
					if td := defs[kind]; td.GVK != nil {
						walk(conv.ObjectType(td, td.GVK.Kind))
					}
				}
			}
		}
		a.m.conv = conv
	})
	return a.m.conv
}

// fieldType names the type of a field: "Container", "list[Container]",
// "dict[string, string]".
func (a *analysis) fieldType(f *types.Field) string {
	if f == nil {
		return "any"
	}
	switch f.Kind {
	case types.KindObject:
		if f.Ref != "" {
			if td := a.objDef(f); td != nil && td.Name != "" {
				return td.Name
			}
			return f.Ref[strings.LastIndex(f.Ref, ".")+1:]
		}
		return "object"
	case types.KindArray:
		return "list[" + a.fieldType(f.Items) + "]"
	case types.KindMap:
		return "dict[string, " + a.fieldType(f.Items) + "]"
	case types.KindInteger:
		if f.Format != "" {
			return f.Format
		}
		return "int"
	case types.KindNumber:
		return "number"
	case types.KindBoolean:
		return "bool"
	case types.KindIntOrString:
		return "int | string"
	case types.KindString:
		if f.Format == "date-time" {
			return "string (RFC 3339 time)"
		}
		return "string"
	}
	return f.Kind
}

// fieldDoc is the markdown docs of a field.
func (a *analysis) fieldDoc(f *types.Field, fd *types.Docs, required bool) string {
	var b strings.Builder
	doc := ""
	if fd != nil {
		doc = fd.Doc
	}
	if doc == "" && f != nil && f.Ref != "" && a.m != nil && a.m.docs != nil {
		if td := a.m.docs.Types[f.Ref]; td != nil {
			doc = td.Doc
		}
	}
	b.WriteString(doc)
	var notes []string
	if required {
		notes = append(notes, "Required.")
	}
	if f != nil && len(f.Enum) > 0 {
		notes = append(notes, "One of: `"+strings.Join(quoteAll(f.Enum), "`, `")+"`.")
	}
	if f != nil && f.Default != nil {
		notes = append(notes, fmt.Sprintf("Default: `%v`.", f.Default))
	}
	if len(notes) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(strings.Join(notes, " "))
	}
	return b.String()
}

// enumValues returns a field's allowed values, if the type bundle has them.
func enumValues(t *k8sT) []string { return t.f.Enum }

func quoteAll(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = fmt.Sprintf("%q", x)
	}
	return out
}

// Values schemas.

func sortedFields(s *schema.Schema) []string {
	if len(s.FieldOrder) == len(s.Fields) {
		return s.FieldOrder
	}
	return sortedKeys(s.Fields)
}

// schemaType names a schema: "string", "list[string]", "core/v1.ResourceRequirements".
func schemaType(s *schema.Schema) string {
	if s == nil {
		return "any"
	}
	switch s.Kind {
	case schema.List:
		return "list[" + schemaType(s.Items) + "]"
	case schema.Map:
		return "dict[string, " + schemaType(s.Items) + "]"
	case schema.Enum:
		var vs []string
		for _, v := range s.EnumValues {
			vs = append(vs, scalarString(v))
		}
		return strings.Join(vs, " | ")
	case schema.K8s:
		return s.K8sType
	case schema.OneOf:
		var vs []string
		for _, alt := range s.Alternatives {
			vs = append(vs, schemaType(alt))
		}
		return strings.Join(vs, " | ")
	case schema.Object:
		if s.DepAlias != "" {
			return "values of dependency " + s.DepAlias
		}
		return "object"
	}
	return s.Kind
}

func scalarString(v any) string {
	switch v := v.(type) {
	case string:
		return fmt.Sprintf("%q", v)
	case nil:
		return "null"
	}
	return fmt.Sprint(v)
}

// valueDoc is the markdown docs of a values field.
func valueDoc(s *schema.Schema) string {
	var parts []string
	if s.Doc != "" {
		parts = append(parts, s.Doc)
	}
	if s.Deprecated != "" {
		parts = append(parts, "**Deprecated:** "+s.Deprecated)
	}
	var notes []string
	switch {
	case s.HasDefault:
		if d := compact(s.Default); d != "" {
			notes = append(notes, "Default: `"+d+"`.")
		}
	case s.Optional:
		notes = append(notes, "Optional.")
	case s.Kind != schema.Object && s.Kind != schema.Any:
		notes = append(notes, "Required.")
	}
	if s.Format != "" {
		notes = append(notes, "Format: `"+s.Format+"`.")
	}
	if s.Min != nil {
		notes = append(notes, fmt.Sprintf("Minimum: %v.", *s.Min))
	}
	if s.Max != nil {
		notes = append(notes, fmt.Sprintf("Maximum: %v.", *s.Max))
	}
	if s.Pattern != nil {
		notes = append(notes, "Pattern: `"+s.Pattern.String()+"`.")
	}
	if s.Sensitive {
		notes = append(notes, "Sensitive.")
	}
	if len(notes) > 0 {
		parts = append(parts, strings.Join(notes, " "))
	}
	return strings.Join(parts, "\n\n")
}

// compact formats a default value on one line, or "" if it is long.
func compact(v any) string {
	var s string
	switch v := v.(type) {
	case map[string]any:
		if len(v) == 0 {
			return "{}"
		}
		var parts []string
		for _, k := range sortedKeys(v) {
			parts = append(parts, fmt.Sprintf("%q: %s", k, compact(v[k])))
		}
		s = "{" + strings.Join(parts, ", ") + "}"
	case []any:
		var parts []string
		for _, x := range v {
			parts = append(parts, compact(x))
		}
		s = "[" + strings.Join(parts, ", ") + "]"
	default:
		s = scalarString(v)
	}
	if len(s) > 120 {
		return ""
	}
	return s
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
