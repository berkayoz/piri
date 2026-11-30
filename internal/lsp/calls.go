package lsp

import (
	"path/filepath"
	"sort"

	"go.starlark.net/syntax"
)

// Call hierarchy: the callers of a def (references in call position,
// grouped by the def or file making the call) and the defs and
// constructors it calls.

func (s *Server) prepareCallHierarchy(d *document, pos Position) []callHierarchyItem {
	_, y, _, _ := s.symbolAt(d, d.t.offset(pos))
	if y == nil || y.isValue() || y.b == nil || y.b.kind != bDef {
		return nil
	}
	return []callHierarchyItem{s.defItem(y.b.file, y.b.def)}
}

// defItem describes a def.
func (s *Server) defItem(f *starFile, d *syntax.DefStmt) callHierarchyItem {
	t := newText(f.t.src, s.utf8)
	start, end := nodeOffsets(f, d)
	nstart, nend := nodeOffsets(f, d.Name)
	return callHierarchyItem{
		Name: d.Name.Name, Kind: symFunction, Detail: f.name,
		URI: pathToURI(f.path), Range: t.rangeOf(start, end), SelectionRange: t.rangeOf(nstart, nend),
	}
}

// fileItem describes a file, the caller of calls at its top level.
func (s *Server) fileItem(f *starFile) callHierarchyItem {
	r := Range{}
	return callHierarchyItem{Name: filepath.Base(f.path), Kind: symModule, Detail: f.name, URI: pathToURI(f.path), Range: r, SelectionRange: r}
}

// itemDef finds the def a call hierarchy item names.
func (s *Server) itemDef(item callHierarchyItem) (*analysis, *symbol) {
	p := uriToPath(item.URI)
	if p == "" {
		return nil, nil
	}
	a := s.newAnalysis(s.modelFor(p))
	f := a.file(p)
	if f == nil || f.ast == nil {
		return nil, nil
	}
	off := newText(f.t.src, s.utf8).offset(item.SelectionRange.Start)
	y, _, _ := a.symbolIn(f, off)
	if y == nil || y.isValue() || y.b == nil || y.b.kind != bDef {
		return nil, nil
	}
	return a, y
}

func (s *Server) incomingCalls(item callHierarchyItem) []callHierarchyIncomingCall {
	out := []callHierarchyIncomingCall{}
	a, y := s.itemDef(item)
	if y == nil {
		return out
	}
	type key struct {
		path string
		def  *syntax.DefStmt
	}
	index := map[key]int{}
	texts := map[string]*text{}
	for _, r := range s.references(a, y, "") {
		if !r.callee {
			continue
		}
		k := key{r.path, r.caller}
		i, ok := index[k]
		if !ok {
			from := s.fileItem(r.f)
			if r.caller != nil {
				from = s.defItem(r.f, r.caller)
			}
			i = len(out)
			index[k] = i
			out = append(out, callHierarchyIncomingCall{From: from})
		}
		out[i].FromRanges = append(out[i].FromRanges, s.refRange(texts, r))
	}
	return out
}

func (s *Server) outgoingCalls(item callHierarchyItem) []callHierarchyOutgoingCall {
	out := []callHierarchyOutgoingCall{}
	a, y := s.itemDef(item)
	if y == nil {
		return out
	}
	f, def := y.b.file, y.b.def
	t := newText(f.t.src, s.utf8)
	index := map[Location]int{}
	add := func(to callHierarchyItem, callee syntax.Node) {
		k := Location{URI: to.URI, Range: to.SelectionRange}
		i, ok := index[k]
		if !ok {
			i = len(out)
			index[k] = i
			out = append(out, callHierarchyOutgoingCall{To: to})
		}
		start, end := nodeOffsets(f, callee)
		out[i].FromRanges = append(out[i].FromRanges, t.rangeOf(start, end))
	}
	for _, st := range def.Body {
		syntax.Walk(st, func(n syntax.Node) bool {
			if _, ok := n.(*syntax.DefStmt); ok {
				return false // a nested def makes its own calls
			}
			call, ok := n.(*syntax.CallExpr)
			if !ok {
				return true
			}
			callee := syntax.Node(call.Fn)
			if dot, ok := call.Fn.(*syntax.DotExpr); ok {
				callee = dot.Name
			}
			switch fn := a.typeOf(f, call.Fn, 0).(type) {
			case *funcT:
				if fn.def != nil && fn.file != nil && fn.file.path != "" {
					add(s.defItem(fn.file, fn.def), callee)
				}
			case *ctorT:
				if tg := a.k8sTypeTarget(fn); tg != nil {
					if locs := s.locations(tg); len(locs) > 0 {
						add(callHierarchyItem{Name: fn.name, Kind: symClass, Detail: fn.module, URI: locs[0].URI, Range: locs[0].Range, SelectionRange: locs[0].Range}, callee)
					}
				}
			}
			return true
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].FromRanges[0].Start.Line < out[j].FromRanges[0].Start.Line })
	return out
}
