package lsp

import (
	"path/filepath"

	"go.starlark.net/syntax"
)

// target is a definition site: a node in a parsed file, or the start of
// a file.
type target struct {
	f    *starFile
	id   syntax.Node // nil: the start of path
	path string
	line int // for path without node: 0-based line
}

func (s *Server) definitionStar(doc *document, off int) []Location {
	x := s.starAt(doc, off)
	if x == nil {
		return nil
	}
	t := x.definition()
	if t == nil {
		return nil
	}
	return s.locations(t)
}

func (s *Server) locations(t *target) []Location {
	if t.id == nil {
		if t.path == "" {
			return nil
		}
		p := Position{Line: t.line}
		return []Location{{URI: pathToURI(t.path), Range: Range{Start: p, End: p}}}
	}
	if t.f == nil || t.f.path == "" {
		return nil
	}
	start, end := t.id.Span()
	lt := newText(t.f.t.src, s.utf8)
	r := lt.rangeOf(lt.runeOffset(int(start.Line), int(start.Col)), lt.runeOffset(int(end.Line), int(end.Col)))
	return []Location{{URI: pathToURI(t.f.path), Range: r}}
}

func (x *at) definition() *target {
	a := x.a
	switch n := x.node.(type) {
	case *syntax.Ident:
		switch p := x.parent().(type) {
		case *syntax.DotExpr:
			if p.Name == n {
				parent := a.typeOf(x.f, p.X, 0)
				if t := a.memberTarget(a.attr(parent, n.Name)); t != nil {
					return t
				}
				return a.fieldTarget(parent, n.Name)
			}
		case *syntax.BinaryExpr:
			if call, ok := x.grandparent().(*syntax.CallExpr); ok && p.Op == syntax.EQ && p.X == n {
				callee := a.typeOf(x.f, call.Fn, 0)
				if ct, ok := callee.(*ctorT); ok {
					return a.fieldTarget(ct, n.Name)
				}
				if fn, ok := callee.(*funcT); ok && fn.def != nil {
					for _, b := range paramBindings(fn.file, fn.def, fn.def.Params) {
						if b.name == n.Name {
							return &target{f: fn.file, id: b.id}
						}
					}
				}
				return nil
			}
		case *syntax.LoadStmt:
			for i := range p.To {
				if p.To[i] == n || p.From[i] == n {
					label, _ := p.Module.Value.(string)
					return a.symbolTarget(x.f, label, p.From[i].Name)
				}
			}
		}
		b := a.lookup(x.f, n.Name, n.NamePos)
		if b == nil || b.kind == bUniverse {
			return nil
		}
		if b.kind == bLoad {
			label, _ := b.load.Module.Value.(string)
			if t := a.symbolTarget(b.file, label, b.load.From[b.index].Name); t != nil {
				return t
			}
		}
		if b.kind == bParam && n.Name == "ctx" && b.id == n {
			return nil
		}
		return &target{f: b.file, id: b.id}
	case *syntax.Literal:
		label, _ := n.Value.(string)
		switch p := x.parent().(type) {
		case *syntax.LoadStmt:
			if p.Module == n {
				return a.moduleTarget(x.f, label)
			}
		case *syntax.DictEntry:
			if p.Key == n {
				dict := a.expected(x.f, x.chain, len(x.chain)-3)
				t, _ := a.keyType(dict, label)
				if tg := a.memberTarget(t); tg != nil {
					return tg
				}
				return a.fieldTarget(a.indexable(dict), label)
			}
		case *syntax.IndexExpr:
			if p.Y == n {
				parent := a.typeOf(x.f, p.X, 0)
				if tg := a.memberTarget(a.index(parent, label)); tg != nil {
					return tg
				}
				return a.fieldTarget(a.indexable(parent), label)
			}
		case *syntax.CallExpr:
			fn, _ := a.typeOf(x.f, p.Fn, 0).(*funcT)
			if fn != nil && fn.name == "s.dep" && x.f.scope != nil {
				if dep := x.f.scope.deps[label]; dep != nil {
					return a.schemaTarget(dep, nil)
				}
			}
			if fn != nil && fn.name == "s.crd" && len(p.Args) > 1 && p.Args[1] == n {
				return crdTarget(a.crdCtor(x.f.scope, stringArg(p, 0), label))
			}
			if fn != nil && fn.name == "s.k8s" && len(p.Args) > 1 && p.Args[1] == n {
				return a.k8sTypeTarget(a.k8sCtor(stringArg(p, 0), label))
			}
		}
	}
	return nil
}

// memberTarget is the definition of a value: a values field's schema
// entry, a def, or a CRD.
func (a *analysis) memberTarget(t typ) *target {
	switch t := t.(type) {
	case *valT:
		return a.schemaTarget(t.scope, t.path)
	case *valsT:
		return a.memberTarget(t.alts[0])
	case *funcT:
		if t.def != nil {
			return &target{f: t.file, id: t.def.Name}
		}
	case *ctorT:
		return a.k8sTypeTarget(t)
	}
	return nil
}

func crdTarget(t *ctorT) *target {
	if t == nil || t.crd == nil || t.crd.file == "" {
		return nil
	}
	return &target{path: t.crd.file, line: docLine(t.crd.file, t.crd.doc)}
}

// symbolTarget is the definition of name in the module label names.
func (a *analysis) symbolTarget(f *starFile, label, name string) *target {
	r := a.resolveLabel(f, label)
	switch r.kind {
	case modStar:
		if b := a.symbolBinding(r, name); b != nil {
			if b.kind == bLoad {
				l, _ := b.load.Module.Value.(string)
				return a.symbolTarget(b.file, l, b.load.From[b.index].Name)
			}
			return &target{f: b.file, id: b.id}
		}
		return &target{path: r.path}
	case modCRD:
		return crdTarget(a.crdCtor(r.scope, r.gv, name))
	case modK8s:
		return a.k8sTypeTarget(a.k8sCtor(r.gv, name))
	}
	return nil
}

func (a *analysis) moduleTarget(f *starFile, label string) *target {
	r := a.resolveLabel(f, label)
	switch {
	case r.kind == modStar && r.file != nil:
		return &target{path: r.path}
	case r.kind == modK8s:
		if s := a.k8sStub(r.gv); s != nil {
			return &target{path: s.path}
		}
	}
	return nil
}

// schemaTarget is the entry of a values path in a package's schema file.
func (a *analysis) schemaTarget(sc *scopeInfo, path []string) *target {
	if sc == nil || sc.schemaFile == "" {
		return nil
	}
	p := filepath.Join(sc.dir, filepath.FromSlash(sc.schemaFile))
	f := a.file(p)
	if f == nil || f.ast == nil {
		return &target{path: p}
	}
	b := choose(collect(f, f.ast.Stmts), "schema", syntax.Position{Line: 1 << 30})
	if b == nil || b.rhs == nil {
		return &target{path: p}
	}
	if len(path) == 0 {
		return &target{f: f, id: b.id}
	}
	for _, fd := range a.schemaFields(sc) {
		if equalPath(fd.path, path) {
			return &target{f: fd.f, id: fd.node}
		}
	}
	if t := a.schemaWalk(f, b.rhs, path, 0); t != nil {
		return t
	}
	return &target{f: f, id: b.id}
}

// schemaWalk follows a values path through the s.* calls of a schema
// expression and returns the deepest field it finds.
func (a *analysis) schemaWalk(f *starFile, e syntax.Expr, path []string, depth int) *target {
	if depth > maxDepth || len(path) == 0 {
		return nil
	}
	if id, ok := e.(*syntax.Ident); ok {
		b := a.lookup(f, id.Name, id.NamePos)
		switch {
		case b == nil:
			return nil
		case b.kind == bAssign && b.rhs != nil:
			return a.schemaWalk(b.file, b.rhs, path, depth+1)
		case b.kind == bLoad:
			label, _ := b.load.Module.Value.(string)
			r := a.resolveLabel(f, label)
			if sb := a.symbolBinding(r, b.load.From[b.index].Name); sb != nil && sb.rhs != nil {
				return a.schemaWalk(sb.file, sb.rhs, path, depth+1)
			}
		}
		return nil
	}
	call, ok := e.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok {
		return nil
	}
	var positional []syntax.Expr
	for _, arg := range call.Args {
		if b, ok := arg.(*syntax.BinaryExpr); !ok || b.Op != syntax.EQ {
			positional = append(positional, arg)
		}
	}
	switch dot.Name.Name {
	case "object":
		for _, arg := range call.Args {
			b, ok := arg.(*syntax.BinaryExpr)
			if !ok || b.Op != syntax.EQ {
				continue
			}
			if id, ok := b.X.(*syntax.Ident); ok && id.Name == path[0] {
				if t := a.schemaWalk(f, b.Y, path[1:], depth+1); t != nil {
					return t
				}
				return &target{f: f, id: id}
			}
		}
	case "list", "map":
		if (path[0] == "[]" || path[0] == "*") && len(positional) > 0 {
			return a.schemaWalk(f, positional[0], path[1:], depth+1)
		}
	case "one_of":
		for _, alt := range positional {
			if t := a.schemaWalk(f, alt, path, depth+1); t != nil {
				return t
			}
		}
	case "dep":
		alias := stringArg(call, 0)
		if f.scope != nil && f.scope.deps[alias] != nil {
			return a.schemaTarget(f.scope.deps[alias], path)
		}
	}
	return nil
}
