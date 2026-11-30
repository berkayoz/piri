package lsp

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/eval"
)

// Document symbols: defs and globals of a .star file, and in schema
// files the tree of values fields.

func (s *Server) documentSymbols(d *document) []documentSymbol {
	out := []documentSymbol{}
	if kindOf(d.path) != fileStar {
		return out
	}
	f, err := eval.FileOptions.Parse(d.name(), d.t.src, 0)
	if err != nil {
		return out
	}
	a := s.newAnalysis(s.modelFor(d.path))
	sf := a.newFile(d.path, d.t.src)
	sf.ast = f
	schema := sf.isSchema()
	rng := func(n syntax.Node) Range {
		start, end := n.Span()
		return d.t.rangeOf(d.t.runeOffset(int(start.Line), int(start.Col)), d.t.runeOffset(int(end.Line), int(end.Col)))
	}
	seen := map[string]bool{}
	for _, b := range collect(sf, f.Stmts) {
		if b.kind == bLoad || seen[b.name] {
			continue
		}
		seen[b.name] = true
		sym := documentSymbol{Name: b.name, Kind: symVariable, Range: rng(b.stmt), SelectionRange: rng(b.id)}
		switch {
		case b.kind == bDef:
			sym.Kind = symFunction
			sym.Detail = strings.TrimPrefix(a.defType(sf, b.def).sig, "def "+b.name)
		case isConst(b.name):
			sym.Kind = symConstant
		}
		if schema && b.name == "schema" && b.rhs != nil {
			sym.Kind, sym.Detail = symObject, "values"
			sym.Children = schemaSymbols(b.rhs, rng, 0)
		}
		out = append(out, sym)
	}
	return out
}

// schemaSymbols lists the fields of an s.object(...) call, recursively.
func schemaSymbols(e syntax.Expr, rng func(syntax.Node) Range, depth int) []documentSymbol {
	call, ok := e.(*syntax.CallExpr)
	if !ok || depth > 32 {
		return nil
	}
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok {
		return nil
	}
	switch dot.Name.Name {
	case "object":
		var out []documentSymbol
		for _, arg := range call.Args {
			b, ok := arg.(*syntax.BinaryExpr)
			if !ok || b.Op != syntax.EQ {
				continue
			}
			id, ok := b.X.(*syntax.Ident)
			if !ok || !isSchemaCall(b.Y) {
				continue // an option (doc, default, ...)
			}
			sym := documentSymbol{Name: id.Name, Kind: symField, Detail: schemaCallName(b.Y), Range: rng(b), SelectionRange: rng(id)}
			sym.Children = schemaSymbols(b.Y, rng, depth+1)
			out = append(out, sym)
		}
		return out
	case "list", "map":
		// The fields of an object item.
		for _, arg := range call.Args {
			if b, ok := arg.(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
				continue
			}
			return schemaSymbols(arg, rng, depth+1)
		}
	}
	return nil
}

// isSchemaCall reports whether e looks like a schema: an s.* call or a
// name (a schema fragment defined elsewhere).
func isSchemaCall(e syntax.Expr) bool {
	switch e := e.(type) {
	case *syntax.CallExpr:
		_, ok := e.Fn.(*syntax.DotExpr)
		return ok
	case *syntax.Ident:
		return true
	}
	return false
}

func schemaCallName(e syntax.Expr) string {
	if c, ok := e.(*syntax.CallExpr); ok {
		if dot, ok := c.Fn.(*syntax.DotExpr); ok {
			name := "s." + dot.Name.Name
			if dot.Name.Name == "k8s" || dot.Name.Name == "crd" || dot.Name.Name == "dep" {
				var args []string
				for _, a := range c.Args {
					if lit, ok := a.(*syntax.Literal); ok {
						args = append(args, lit.Raw)
					}
				}
				name += "(" + strings.Join(args, ", ") + ")"
			}
			return name
		}
	}
	if id, ok := e.(*syntax.Ident); ok {
		return id.Name
	}
	return ""
}

// Workspace symbols: defs and globals of the .star files under the
// workspace folders.

const (
	maxSymbolFiles   = 5000
	maxSymbolResults = 200
)

func (s *Server) workspaceSymbols(query string) []symbolInformation {
	out := []symbolInformation{}
	q := strings.ToLower(query)
	files := 0
	for _, root := range s.roots {
		_ = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if de.IsDir() {
				if n := de.Name(); p != root && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "vendor") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".star") || len(out) >= maxSymbolResults {
				return nil
			}
			if files++; files > maxSymbolFiles {
				return filepath.SkipAll
			}
			src, ok := s.readFile(p)
			if !ok {
				return nil
			}
			f, err := eval.FileOptions.Parse(filepath.Base(p), src, 0)
			if err != nil {
				return nil
			}
			t := newText(src, s.utf8)
			container, _ := filepath.Rel(root, p)
			seen := map[string]bool{}
			for _, b := range collect(nil, f.Stmts) {
				if b.kind == bLoad || seen[b.name] || !fuzzy(strings.ToLower(b.name), q) {
					continue
				}
				seen[b.name] = true
				kind := symVariable
				switch {
				case b.kind == bDef:
					kind = symFunction
				case isConst(b.name):
					kind = symConstant
				}
				start, end := b.id.Span()
				r := t.rangeOf(t.runeOffset(int(start.Line), int(start.Col)), t.runeOffset(int(end.Line), int(end.Col)))
				out = append(out, symbolInformation{Name: b.name, Kind: kind, Location: Location{URI: pathToURI(p), Range: r}, ContainerName: filepath.ToSlash(container)})
			}
			return nil
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return matchScore(out[i].Name, q) > matchScore(out[j].Name, q)
	})
	return out
}

// matchScore ranks a fuzzy match: a prefix match first, then matches whose
// letters start words (web_container for "webcont"), then the rest.
func matchScore(name, q string) int {
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, q):
		return 3
	case strings.Contains(lower, q):
		return 2
	}
	// Letters matched at word starts or right after the previous match.
	score, i, prev := 0, 0, -2
	for j := 0; j < len(lower) && i < len(q); j++ {
		if lower[j] != q[i] {
			continue
		}
		if j == prev+1 || j == 0 || lower[j-1] == '_' || name[j] >= 'A' && name[j] <= 'Z' {
			score++
		}
		prev = j
		i++
	}
	if score == len(q) {
		return 1
	}
	return 0
}

// fuzzy reports whether the letters of q appear in name in order.
func fuzzy(name, q string) bool {
	i := 0
	for j := 0; j < len(name) && i < len(q); j++ {
		if name[j] == q[i] {
			i++
		}
	}
	return i == len(q)
}
