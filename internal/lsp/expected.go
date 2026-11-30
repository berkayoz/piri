package lsp

import (
	"go.starlark.net/syntax"
)

// expected returns the type the value chain[i] is expected to have, from
// where it is used: a constructor's keyword argument, a typed dict key, a
// list element, an assignment to a typed field. chain holds the enclosing
// nodes, outermost first.
func (a *analysis) expected(f *starFile, chain []syntax.Node, i int) typ {
	if i < 1 || i >= len(chain) {
		return nil
	}
	node, parent := chain[i], chain[i-1]
	switch p := parent.(type) {
	case *syntax.DictEntry:
		if p.Value != node || i < 2 {
			return nil
		}
		key, ok := literalString(p.Key)
		if !ok {
			return nil
		}
		t, _ := a.keyType(a.expected(f, chain, i-2), key)
		return t
	case *syntax.ListExpr:
		return a.elem(a.expected(f, chain, i-1))
	case *syntax.Comprehension:
		if p.Body == node && !p.Curly {
			return a.elem(a.expected(f, chain, i-1))
		}
	case *syntax.ParenExpr, *syntax.CondExpr:
		return a.expected(f, chain, i-1)
	case *syntax.BinaryExpr:
		switch p.Op {
		case syntax.EQ:
			if p.Y != node || i < 2 {
				return nil
			}
			call, ok := chain[i-2].(*syntax.CallExpr)
			id, isID := p.X.(*syntax.Ident)
			if !ok || !isID {
				return nil
			}
			t, _ := a.kwargType(a.typeOf(f, call.Fn, 0), id.Name)
			return t
		case syntax.PLUS:
			if t := a.expected(f, chain, i-1); t != nil {
				return t
			}
			other := p.X
			if other == node {
				other = p.Y
			}
			return a.typeOf(f, other, 0)
		}
	case *syntax.CallExpr:
		for k, arg := range p.Args {
			if arg != node {
				continue
			}
			if dot, ok := p.Fn.(*syntax.DotExpr); ok && k == 0 {
				switch dot.Name.Name {
				case "merge":
					return a.typeOf(f, dot.X, 0)
				case "append", "insert":
					return a.elem(a.typeOf(f, dot.X, 0))
				case "extend":
					return a.typeOf(f, dot.X, 0)
				}
			}
			if fn, ok := a.typeOf(f, p.Fn, 0).(*funcT); ok && k < len(fn.params) {
				return fn.params[k].t
			}
		}
	case *syntax.AssignStmt:
		if p.RHS == node && (p.Op == syntax.EQ || p.Op == syntax.PLUS_EQ) {
			if id, ok := p.LHS.(*syntax.Ident); ok {
				// A variable takes any value; a dict or list literal is
				// expected to be what its uses expect.
				switch p.RHS.(type) {
				case *syntax.DictExpr, *syntax.ListExpr:
					if p.Op == syntax.EQ {
						return a.expectedByUses(f, id)
					}
				}
				return nil
			}
			return a.typeOf(f, p.LHS, 0)
		}
	}
	return nil
}

// expectedByUses returns what the first use of a variable that expects a
// type expects: values = {...}; t.render(values = values). Completion
// parses a repaired copy of the document without the code after the
// cursor's statement, so the document as it is is searched too.
func (a *analysis) expectedByUses(f *starFile, def *syntax.Ident) typ {
	if f.ast == nil || a.usesDepth > 4 {
		return nil
	}
	a.usesDepth++
	defer func() { a.usesDepth-- }()
	if t := a.usesExpect(f, def); t != nil || f.path == "" {
		return t
	}
	src, ok := a.s.readFile(f.path)
	if !ok || src == f.t.src {
		return nil
	}
	orig := a.newFile(f.path, src)
	if orig.ast == nil {
		return nil
	}
	chain := enclosing(orig.ast, def.NamePos)
	if id, ok := chain[len(chain)-1].(*syntax.Ident); ok && id.Name == def.Name && id.NamePos == def.NamePos {
		return a.usesExpect(orig, id)
	}
	return nil
}

func (a *analysis) usesExpect(f *starFile, def *syntax.Ident) typ {
	b := a.lookup(f, def.Name, def.NamePos)
	if b == nil || b.id != def {
		return nil
	}
	var found typ
	syntax.Walk(f.ast, func(n syntax.Node) bool {
		if found != nil {
			return false
		}
		id, ok := n.(*syntax.Ident)
		if !ok || id == def || id.Name != def.Name {
			return true
		}
		if u := a.lookup(f, id.Name, id.NamePos); u == nil || u.id != def {
			return true
		}
		chain := enclosing(f.ast, id.NamePos)
		if len(chain) > 0 && chain[len(chain)-1] == id {
			found = a.expected(f, chain, len(chain)-1)
		}
		return true
	})
	return found
}

func literalString(e syntax.Expr) (string, bool) {
	lit, ok := e.(*syntax.Literal)
	if !ok {
		return "", false
	}
	s, ok := lit.Value.(string)
	return s, ok
}
