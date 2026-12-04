package lsp

import (
	"fmt"
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/stdlib"
)

// at is the syntax node under the cursor of a Starlark document.
type at struct {
	a     *analysis
	f     *starFile
	chain []syntax.Node
	node  syntax.Node
	pos   syntax.Position
}

func (s *Server) starAt(doc *document, off int) *at {
	a := s.newAnalysis(s.modelFor(doc.path))
	p := parseAt(doc.name(), doc.t.src, off, false)
	if p.ast == nil {
		return nil
	}
	f := a.newFile(doc.path, p.src)
	f.ast = p.ast
	a.files[doc.path] = f
	line, col := doc.t.runePos(off)
	pos := syntax.MakePosition(nil, int32(line), int32(col))
	chain := enclosing(p.ast, pos)
	if len(chain) < 2 {
		return nil
	}
	return &at{a: a, f: f, chain: chain, node: chain[len(chain)-1], pos: pos}
}

func (x *at) parent() syntax.Node {
	if len(x.chain) < 2 {
		return nil
	}
	return x.chain[len(x.chain)-2]
}

func (x *at) grandparent() syntax.Node {
	if len(x.chain) < 3 {
		return nil
	}
	return x.chain[len(x.chain)-3]
}

func (s *Server) hoverStar(doc *document, off int) *hover {
	x := s.starAt(doc, off)
	if x == nil {
		return nil
	}
	md := x.hover()
	if md == "" {
		return nil
	}
	md += s.typeLink(x.a, x.subject())
	start, end := x.node.Span()
	r := doc.t.rangeOf(doc.t.runeOffset(int(start.Line), int(start.Col)), doc.t.runeOffset(int(end.Line), int(end.Col)))
	return &hover{Contents: markupContent{Kind: "markdown", Value: md}, Range: &r}
}

func (x *at) hover() string {
	a := x.a
	switch n := x.node.(type) {
	case *syntax.Ident:
		switch p := x.parent().(type) {
		case *syntax.DotExpr:
			if p.Name == n {
				return a.attrHover(a.typeOf(x.f, p.X, 0), n.Name, x.assigned(p))
			}
		case *syntax.BinaryExpr:
			if call, ok := x.grandparent().(*syntax.CallExpr); ok && p.Op == syntax.EQ && p.X == n {
				_, it := a.kwargType(a.typeOf(x.f, call.Fn, 0), n.Name)
				if it.name != "" {
					return itemHover(fieldItem(it, true), "field")
				}
				return ""
			}
		case *syntax.LoadStmt:
			for i := range p.To {
				if p.To[i] == n || p.From[i] == n {
					label, _ := p.Module.Value.(string)
					return a.typeHover(p.To[i].Name, a.loadSymbol(x.f, label, p.From[i].Name, 0), nil)
				}
			}
		case *syntax.DefStmt:
			if p.Name == n {
				return a.typeHover(n.Name, a.defType(x.f, p), nil)
			}
		}
		b := a.lookup(x.f, n.Name, n.NamePos)
		if b == nil {
			return ""
		}
		return a.typeHover(n.Name, a.bindingType(b, 0), b)
	case *syntax.Literal:
		switch p := x.parent().(type) {
		case *syntax.LoadStmt:
			if p.Module == n {
				label, _ := n.Value.(string)
				return a.moduleHover(x.f, label)
			}
		case *syntax.DictEntry:
			if p.Key == n {
				key, _ := n.Value.(string)
				_, it := a.keyType(a.expected(x.f, x.chain, len(x.chain)-3), key)
				if it.name != "" {
					return itemHover(fieldItem(it, true), "field")
				}
			}
		case *syntax.IndexExpr:
			if p.Y == n {
				key, _ := n.Value.(string)
				_, it := a.keyType(a.indexable(a.typeOf(x.f, p.X, 0)), key)
				if it.name != "" {
					return itemHover(fieldItem(it, x.assigned(p)), "field")
				}
			}
		case *syntax.CallExpr:
			fn, _ := a.typeOf(x.f, p.Fn, 0).(*funcT)
			if fn != nil && len(p.Args) > 1 && p.Args[1] == n {
				gv := stringArg(p, 0)
				name, _ := n.Value.(string)
				switch fn.name {
				case "s.k8s":
					return a.typeHover(name, a.k8sCtor(gv, name), nil)
				case "s.crd":
					return a.typeHover(name, a.crdCtor(x.f.scope, gv, name), nil)
				}
			}
		}
	}
	return ""
}

// assigned reports whether e is the target of the assignment that
// encloses the hovered node (x.f = v, x["f"] = v, x.f += v).
func (x *at) assigned(e syntax.Expr) bool {
	for i := len(x.chain) - 1; i > 0; i-- {
		if x.chain[i] == e {
			as, ok := x.chain[i-1].(*syntax.AssignStmt)
			return ok && as.LHS == e
		}
	}
	return false
}

// attrHover describes attribute name of a value of type t; write if it
// is assigned.
func (a *analysis) attrHover(t typ, name string, write bool) string {
	for _, it := range a.attrs(t) {
		if it.name == name {
			if ct, ok := it.t.(*k8sT); ok && it.doc == "" {
				it.doc = typeDoc(ct)
			}
			return itemHover(fieldItem(it, write), kindWord(it.kind))
		}
	}
	return ""
}

// fieldItem prepares a Kubernetes field's item for hover: where a value
// is given (write), its type is what the field accepts; where it is read,
// the type it reads as, and what assignment accepts after the code.
func fieldItem(it item, write bool) item {
	if it.read == "" {
		return it
	}
	if write {
		it.detail = it.accepts
		return it
	}
	it.detail = it.read
	if it.accepts != it.read {
		note := "Accepts `" + it.accepts + "` on assignment."
		if it.doc != "" {
			note += "\n\n" + it.doc
		}
		it.doc = note
	}
	return it
}

func kindWord(kind int) string {
	switch kind {
	case kindMethod:
		return "method"
	case kindFunction:
		return "function"
	case kindModule:
		return "module"
	case kindProperty:
		return "property"
	}
	return "field"
}

// itemHover renders a completion item as hover markdown.
func itemHover(it item, word string) string {
	var b strings.Builder
	b.WriteString("```python\n")
	switch {
	case it.kind == kindFunction && it.detail != "":
		b.WriteString(it.detail)
	case it.detail != "":
		fmt.Fprintf(&b, "(%s) %s: %s", word, it.name, it.detail)
	default:
		fmt.Fprintf(&b, "(%s) %s", word, it.name)
	}
	b.WriteString("\n```")
	var paths []string
	for _, v := range valueAlts(it.t) {
		if len(v.path) > 0 {
			paths = append(paths, "`"+displayPath(v.path)+"`")
		}
	}
	if len(paths) > 0 {
		fmt.Fprintf(&b, "\nValue %s", strings.Join(paths, " or "))
	}
	if it.doc != "" {
		b.WriteString("\n\n" + it.doc)
	}
	return b.String()
}

func displayPath(path []string) string {
	var b strings.Builder
	for _, seg := range path {
		switch seg {
		case "[]":
			b.WriteString("[]")
		case "*":
			b.WriteString(".<key>")
		default:
			b.WriteString("." + seg)
		}
	}
	return b.String()
}

func typeDoc(t *k8sT) string {
	if t == nil || t.d == nil {
		return ""
	}
	return t.d.Doc
}

// typeHover describes a name holding a value of type t.
func (a *analysis) typeHover(name string, t typ, b *binding) string {
	code := func(s string) string { return "```python\n" + s + "\n```" }
	join := func(parts ...string) string {
		var out []string
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return strings.Join(out, "\n\n")
	}
	switch t := t.(type) {
	case *ctorT:
		head := code(t.name + "(**fields)")
		where := "`" + t.module + "`"
		if t.crd == nil && a.m != nil {
			where += " · Kubernetes " + a.m.minor
		}
		return join(head+"\n"+where, ctorDoc(t), a.requiredFields(t.f))
	case *funcT:
		sig := t.sig
		if sig == "" {
			sig = t.name + "(...)"
		}
		return join(code(sig), t.doc)
	case *structT:
		return join(code("(module) "+t.name), t.doc)
	case *valT:
		it := item{name: name, detail: schemaType(t.s), doc: valueDoc(t.s), t: t}
		if len(t.path) == 0 {
			it.detail = "values"
			it.doc = "The package's validated, defaulted values."
		}
		return itemHover(it, "values")
	case *valsT:
		first := t.alts[0]
		return itemHover(item{name: name, detail: schemaType(first.s), doc: valueDoc(first.s), t: t}, "values")
	case *k8sT:
		return join(code(fmt.Sprintf("(%s) %s: %s", bindWord(b), name, a.fieldType(t.f))), typeDoc(t))
	case *basicT:
		if t.name == "constant" {
			return code(name)
		}
		return code(fmt.Sprintf("(%s) %s: %s", bindWord(b), name, t.name))
	}
	if b != nil && b.kind != bUniverse {
		return code(fmt.Sprintf("(%s) %s", bindWord(b), name))
	}
	return ""
}

func bindWord(b *binding) string {
	if b != nil && b.kind == bParam {
		return "parameter"
	}
	return "variable"
}

// requiredFields lists the required fields of a constructor's type.
func (a *analysis) requiredFields(f *types.Field) string {
	td := a.objDef(f)
	if td == nil || len(td.Required) == 0 {
		return ""
	}
	var rs []string
	for _, r := range td.Required {
		if td.GVK != nil && (r == "apiVersion" || r == "kind") {
			continue
		}
		rs = append(rs, "`"+r+"`")
	}
	if len(rs) == 0 {
		return ""
	}
	return "Required: " + strings.Join(rs, ", ") + "."
}

// moduleHover describes the module a load() label names.
func (a *analysis) moduleHover(f *starFile, label string) string {
	r := a.resolveLabel(f, label)
	code := "```python\nload(\"" + label + "\", ...)\n```\n"
	switch r.kind {
	case modK8s:
		if a.m == nil || a.m.bundle == nil || a.m.bundle.Module(r.gv) == nil {
			return code + "Unknown Kubernetes module."
		}
		return fmt.Sprintf("%sKubernetes %s types of `%s`: %d constructors.", code, a.m.minor, r.gv, len(a.m.bundle.Module(r.gv)))
	case modCRD:
		if r.scope == nil || r.scope.crdTypes == nil || r.scope.crdTypes.Module(r.gv) == nil {
			return code + "No CRD visible to the package serves this group/version."
		}
		return code + "CRD kinds: " + strings.Join(sortedKeys(r.scope.crdTypes.Module(r.gv)), ", ") + "."
	case modSchema:
		return code + "The values schema DSL: `s`."
	case modLifecycle:
		return code + "Lifecycle phases: `phase`."
	case modStar:
		if r.file == nil {
			return code + "No such file."
		}
		d := ""
		if r.file.ast != nil {
			d = docstring(r.file.ast.Stmts)
		}
		if r.file.std {
			name := strings.TrimSuffix(strings.TrimPrefix(label, "@std//"), ".star")
			if _, ok := stdlib.Source(name); ok {
				return code + "Standard library module (embedded in piri).\n\n" + d
			}
		}
		if r.scope != nil && r.scope != f.scope {
			return code + "From " + r.scope.label + ".\n\n" + d
		}
		return code + d
	}
	return ""
}
