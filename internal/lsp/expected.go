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
			if _, ok := p.LHS.(*syntax.Ident); ok {
				return nil // a variable takes any value
			}
			return a.typeOf(f, p.LHS, 0)
		}
	}
	return nil
}

func literalString(e syntax.Expr) (string, bool) {
	lit, ok := e.(*syntax.Literal)
	if !ok {
		return "", false
	}
	s, ok := lit.Value.(string)
	return s, ok
}
