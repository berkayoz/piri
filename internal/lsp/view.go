package lsp

// The checker (go.starlark.net/types, through eval.Analysis) decides what
// type a Starlark expression has. This file turns its types into the
// language server's descriptions of them (typ): Kubernetes types with
// their docs, values with their schema paths, functions with their
// signatures and docs, records and modules with their members.

import (
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/startype"
)

// checked returns the type analysis of file f, or nil (no model, or a
// file outside the packages).
func (a *analysis) checked(f *starFile) *eval.Analysis {
	if f == nil || f.ast == nil || a.m == nil || a.m.ev == nil {
		return nil
	}
	if f.analyzed {
		return f.an
	}
	f.analyzed = true
	var es *eval.Scope
	var file, orig string
	switch {
	case f.std:
		file = strings.TrimSuffix(strings.TrimPrefix(f.name, "@std//"), ".star")
		src, ok := eval.StdSource(file)
		if !ok {
			return nil
		}
		orig = string(src)
	case f.scope != nil:
		es = a.m.scopes[f.scope]
		if es == nil {
			return nil
		}
		file = f.name
		src, ok := a.s.readFile(f.path)
		if !ok {
			src = f.t.src
		}
		orig = src
	default:
		return nil
	}
	a.m.mu.Lock()
	defer a.m.mu.Unlock()
	// The model keeps the last analysis of each file, for the next
	// requests while the text and the file are unchanged.
	key := f.path + "\x00" + f.name
	if c := a.m.analyses[key]; c != nil && c.text == f.t.src && c.orig == orig {
		f.an = c.an
		return f.an
	}
	f.an = a.m.ev.Analyze(es, file, []byte(orig), []byte(f.t.src))
	if a.m.analyses == nil {
		a.m.analyses = map[string]*cachedAnalysis{}
	}
	a.m.analyses[key] = &cachedAnalysis{text: f.t.src, orig: orig, an: f.an}
	return f.an
}

// cachedAnalysis is a model's last analysis of a file.
type cachedAnalysis struct {
	text, orig string
	an         *eval.Analysis
}

// stType is the checker's type of an expression of f, or nil.
func (a *analysis) stType(f *starFile, e syntax.Expr) st.Type {
	return a.checked(f).Type(e)
}

// view describes a checker type. name is the expression's name, for
// modules and functions ("yaml", "yaml.encode"). depth bounds the
// descriptions of members.
func (a *analysis) view(t st.Type, name string, depth int) typ {
	if t == nil || t == st.Any || depth > 3 {
		return nil
	}
	switch t := t.(type) {
	case *st.UnionType:
		var some []st.Type
		for _, u := range st.Unfold(t) {
			if u != st.None {
				some = append(some, u)
			}
		}
		if len(some) == 1 {
			return a.view(some[0], name, depth)
		}
		// Values["image"] | Values["webhook.image"]
		var alts []*valT
		for _, u := range some {
			v, ok := a.view(u, name, depth).(*valT)
			if !ok {
				return &basicT{name: t.String()}
			}
			alts = append(alts, v)
		}
		return valsOf(alts)
	case *typed.ObjectType:
		return &k8sT{f: &types.Field{Kind: types.KindObject, Obj: t.Def()}, d: a.objectDocs(t)}
	case *typed.ListType:
		return &k8sT{f: &types.Field{Kind: types.KindArray, Items: a.fieldOf(t.Elem())}, d: a.elemDocs(t.Elem())}
	case *typed.MapType:
		return &k8sT{f: &types.Field{Kind: types.KindMap, Items: a.fieldOf(t.Elem())}, d: a.elemDocs(t.Elem())}
	case *typed.InputType:
		// What a field or argument accepts: described as the field's
		// type, so that dict keys complete as its fields.
		return a.view(t.Of(), name, depth)
	case *typed.ConstructorType:
		return a.ctorView(t)
	case *schema.ValuesType:
		return &valT{s: t.Schema(), path: t.Path(), scope: a.scopeOfSchema(t.Root())}
	case *schema.InputType:
		// Values passed to a render: keys complete like the values.
		return &valT{s: t.Root(), scope: a.scopeOfSchema(t.Root())}
	case *startype.Function:
		return a.funcView(t.Name, t, t.Text, t.ParamDocs, depth)
	case *st.TypeFunctionType:
		return &funcT{name: name, sig: name + "(...)", doc: starlarkDoc(name)}
	case st.CallableType:
		return a.funcView(name, t, starlarkDoc(name), nil, depth)
	case *startype.Record:
		s := &structT{name: t.String(), doc: t.Doc()}
		for _, n := range t.FieldNames() {
			s.members = append(s.members, &member{name: n, doc: t.FieldDoc(n), t: a.view(t.Field(n, nil), name+"."+n, depth+1)})
		}
		return s
	case *st.StructType:
		s := &structT{name: name}
		for _, n := range t.FieldNames() {
			s.members = append(s.members, &member{name: n, t: a.view(t.Field(n, nil), name+"."+n, depth+1)})
		}
		return s
	}
	switch {
	case t == st.Str:
		return stringT
	case t == st.Int:
		return intT
	case t == st.Bool:
		return boolT
	case t == st.Bytes:
		return bytesT
	case t == quantity.Type:
		return &basicT{name: "Quantity"}
	}
	if _, _, ok := st.MappingTypes(t); ok {
		return dictT
	}
	if _, ok := st.SequenceElemType(t); ok {
		return listT
	}
	return &basicT{name: t.String()}
}

// funcView describes a callable.
func (a *analysis) funcView(name string, c st.CallableType, doc string, paramDocs map[string]string, depth int) *funcT {
	fn := &funcT{name: name, doc: doc, ret: a.view(c.ResultType(), "", depth+1)}
	fn.sig = name + signature(c)
	for i, p := range c.ParamNames() {
		fn.params = append(fn.params, param{name: p, doc: paramDocs[p], t: a.view(c.ParamType(i), "", depth+1)})
	}
	return fn
}

// ctorView describes a constructor.
func (a *analysis) ctorView(t *typed.ConstructorType) *ctorT {
	obj := t.Object()
	def := obj.Def()
	c := &ctorT{f: &types.Field{Kind: types.KindObject, Obj: def}, d: a.objectDocs(obj), name: obj.String()}
	root := obj.Root()
	_, inBundle := a.defName(root.Def())
	switch {
	case root.Def().GVK != nil && !inBundle:
		gvk := *root.Def().GVK
		c.module = "@crd//" + gvk.APIVersion()
		c.crd = &crdInfo{}
		if a.m != nil {
			for _, sc := range a.allScopes() {
				if info := sc.crds[gvk]; info != nil {
					c.crd = info
					break
				}
			}
		}
		if obj.Path() != "" {
			c.name = root.String() + ".type(" + obj.Path() + ")"
		}
	default:
		c.module = "@k8s//" + def.Module
		if name, ok := a.defName(def); ok {
			c.f = &types.Field{Kind: types.KindObject, Ref: name}
		}
	}
	return c
}

// defName is the bundle's definition name of a Kubernetes type.
func (a *analysis) defName(def *types.TypeDef) (string, bool) {
	if a.m == nil {
		return "", false
	}
	name, ok := a.m.defName[def]
	return name, ok
}

// objectDocs returns the docs of the fields of an object type: the
// named type's, or the docs at its path in its CRD.
func (a *analysis) objectDocs(t *typed.ObjectType) *types.Docs {
	if a.m == nil {
		return nil
	}
	if name, ok := a.m.defName[t.Def()]; ok && a.m.docs != nil {
		return a.m.docs.Types[name]
	}
	root := t.Root().Def()
	if root.GVK == nil {
		return nil
	}
	var d *types.Docs
	for _, sc := range a.allScopes() {
		if info := sc.crds[*root.GVK]; info != nil {
			d = info.docs
			break
		}
	}
	// The docs of list items and map values are those of the field.
	for _, seg := range splitPath(t.Path()) {
		if seg != "[]" {
			d = d.Field(seg)
		}
	}
	return d
}

// splitPath splits "spec.endpoints[]" into spec, endpoints, [].
func splitPath(p string) []string {
	var out []string
	for _, part := range strings.Split(p, ".") {
		name := strings.TrimRight(part, "[]")
		if name != "" {
			out = append(out, name)
		}
		for range (len(part) - len(name)) / 2 {
			out = append(out, "[]")
		}
	}
	return out
}

func (a *analysis) elemDocs(t st.Type) *types.Docs {
	if o, ok := t.(*typed.ObjectType); ok {
		return a.objectDocs(o)
	}
	return nil
}

// fieldOf is the schema of a value of a Kubernetes field type.
func (a *analysis) fieldOf(t st.Type) *types.Field {
	switch t := t.(type) {
	case *typed.ObjectType:
		if a.m != nil {
			if name, ok := a.m.defName[t.Def()]; ok {
				return &types.Field{Kind: types.KindObject, Ref: name}
			}
		}
		return &types.Field{Kind: types.KindObject, Obj: t.Def()}
	case *typed.ListType:
		return &types.Field{Kind: types.KindArray, Items: a.fieldOf(t.Elem())}
	case *typed.MapType:
		return &types.Field{Kind: types.KindMap, Items: a.fieldOf(t.Elem())}
	}
	switch t.String() {
	case "str":
		return &types.Field{Kind: types.KindString}
	case "int":
		return &types.Field{Kind: types.KindInteger}
	case "bool":
		return &types.Field{Kind: types.KindBoolean}
	case "int | float":
		return &types.Field{Kind: types.KindNumber}
	case "int | str":
		return &types.Field{Kind: types.KindIntOrString}
	case "str | int | float | Quantity":
		return &types.Field{Kind: types.KindQuantity}
	}
	return &types.Field{Kind: types.KindAny}
}

// scopeOfSchema returns the package whose values schema root is.
func (a *analysis) scopeOfSchema(root *schema.Schema) *scopeInfo {
	if root == nil {
		return nil
	}
	for _, sc := range a.allScopes() {
		if sc.schema == root {
			return sc
		}
	}
	return nil
}

func (a *analysis) allScopes() []*scopeInfo {
	var out []*scopeInfo
	if a.m != nil {
		a.m.walk(func(sc *scopeInfo) { out = append(out, sc) })
	}
	return out
}

// starlarkDoc documents a Starlark built-in function.
func starlarkDoc(name string) string {
	switch name {
	case "fail":
		return "Aborts the render with an error and a stack trace."
	case "print":
		return "Prints to stderr, only with `--debug`, prefixed `[pkg@ver file:line]`."
	case "":
		return ""
	}
	if starlark.Universe.Has(name) {
		return "Starlark built-in function `" + name + "`."
	}
	return ""
}

// signature formats a callable type in Python notation:
// "(name: str, /, *, url: bool = ...) -> str". Any is left out.
func signature(c st.CallableType) string {
	var parts []string
	names := c.ParamNames()
	param := func(prefix, name string, t st.Type, optional bool) string {
		p := prefix + name
		if t != nil && t != st.Any {
			p += ": " + t.String()
		}
		if optional {
			p += " = ..."
		}
		return p
	}
	for i, n := range names {
		if i == c.NumPositionalParams() {
			if v := c.VarargsType(); v != nil {
				parts = append(parts, param("*", "args", v, false))
			} else {
				parts = append(parts, "*")
			}
		}
		parts = append(parts, param("", n, c.ParamType(i), !c.IsMandatory(i)))
		if i+1 == c.NumPositionalOnlyParams() {
			parts = append(parts, "/")
		}
	}
	if v := c.VarargsType(); v != nil && c.NumPositionalParams() == len(names) {
		parts = append(parts, param("*", "args", v, false))
	}
	if k := c.KwargsType(); k != nil {
		parts = append(parts, param("**", "kwargs", k, false))
	}
	out := "(" + strings.Join(parts, ", ") + ")"
	if r := c.ResultType(); r != st.Any {
		out += " -> " + r.String()
	}
	return out
}
