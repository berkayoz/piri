package lsp

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/stdlib"
)

// Auto-import: names that a load() would bring in, offered by completion
// and by the quick fix for undefined names, with the edit that adds the
// load.

// importCand is a name some module exports.
type importCand struct {
	item
	label string // the load() label
	rank  int    // lower sorts first
}

// importCandidates lists the names file f could load, other than those
// it already binds.
func (a *analysis) importCandidates(f *starFile) []importCand {
	bound := map[string]bool{}
	if f.ast != nil {
		for _, b := range collect(f, f.ast.Stmts) {
			bound[b.name] = true
		}
	}
	var out []importCand
	add := func(label string, rank int, items []item) {
		for _, it := range items {
			if !bound[it.name] {
				out = append(out, importCand{item: it, label: label, rank: rank})
			}
		}
	}
	add("@std//schema", 1, a.exports(moduleRef{kind: modSchema}))
	if f.isSchema() {
		return out // schema files load little else
	}
	add("@std//lifecycle", 1, a.exports(moduleRef{kind: modLifecycle}))
	for _, name := range stdlib.Names() {
		add("@std//"+name, 1, a.exports(a.stdRef(name)))
	}
	if a.m != nil && a.m.bundle != nil {
		for _, gv := range a.m.bundle.Modules() {
			rank := 2
			if strings.Contains(gv, "alpha") || strings.Contains(gv, "beta") {
				rank = 4
			}
			r := moduleRef{kind: modK8s, gv: gv}
			for _, it := range a.exports(r) {
				if ct, ok := it.t.(*ctorT); ok {
					if td := a.objDef(ct.f); td == nil || td.GVK == nil {
						it.sort = "1" // types that aren't kinds after kinds
					}
				}
				if !bound[it.name] {
					out = append(out, importCand{item: it, label: "@k8s//" + gv, rank: rank})
				}
			}
		}
	}
	sc := f.scope
	if sc == nil {
		return out
	}
	if sc.crdTypes != nil {
		for _, gv := range sc.crdTypes.Modules() {
			add("@crd//"+gv, 2, a.exports(moduleRef{kind: modCRD, gv: gv, scope: sc}))
		}
	}
	for _, rel := range packageStarFiles(sc.dir) {
		p := filepath.Join(sc.dir, filepath.FromSlash(rel))
		if p == f.path || p == filepath.Join(sc.dir, filepath.FromSlash(sc.schemaFile)) || strings.HasSuffix(rel, "_test.star") || rel == "main.star" {
			continue
		}
		add("//"+rel, 0, a.exports(moduleRef{kind: modStar, path: p, file: a.file(p), scope: sc}))
	}
	for _, alias := range sc.aliases {
		dep := sc.deps[alias]
		if !dep.library {
			continue
		}
		for _, rel := range packageStarFiles(dep.dir) {
			label := "@" + alias + "//" + rel
			if rel == "lib.star" {
				label = "@" + alias
			}
			p := filepath.Join(dep.dir, filepath.FromSlash(rel))
			add(label, 1, a.exports(moduleRef{kind: modStar, path: p, file: a.file(p), scope: dep}))
		}
	}
	return out
}

// Load edits.

// loadInfo is a top-level load() of a document.
type loadInfo struct {
	stmt    *syntax.LoadStmt
	label   string
	pairs   [][2]string // local name, exported name
	start   int         // byte offsets of the statement
	end     int
	oneLine bool
}

func loadsOf(t *text, f *syntax.File) []loadInfo {
	var out []loadInfo
	if f == nil {
		return nil
	}
	for _, st := range f.Stmts {
		ld, ok := st.(*syntax.LoadStmt)
		if !ok {
			continue
		}
		start, end := ld.Span()
		li := loadInfo{stmt: ld, label: ld.ModuleName()}
		li.start = t.runeOffset(int(start.Line), int(start.Col))
		li.end = t.runeOffset(int(end.Line), int(end.Col)) + 1 // past ")"
		li.oneLine = start.Line == end.Line
		for i := range ld.To {
			li.pairs = append(li.pairs, [2]string{ld.To[i].Name, ld.From[i].Name})
		}
		out = append(out, li)
	}
	return out
}

// labelKey orders load labels: @-labels alphabetically, then package
// files (//...), as the examples do.
func labelKey(label string) string {
	if strings.HasPrefix(label, "//") {
		return "1" + label
	}
	return "0" + label
}

const loadWidth = 88

// renderLoad writes a load statement: on one line if it fits (and multi
// is false), else one argument per line.
func renderLoad(label string, pairs [][2]string, multi bool) string {
	args := []string{strconv.Quote(label)}
	for _, p := range pairs {
		if p[0] == p[1] {
			args = append(args, strconv.Quote(p[1]))
		} else {
			args = append(args, p[0]+" = "+strconv.Quote(p[1]))
		}
	}
	line := "load(" + strings.Join(args, ", ") + ")"
	if !multi && len(line) <= loadWidth {
		return line
	}
	return "load(\n    " + strings.Join(args, ",\n    ") + ",\n)"
}

// insertPair adds a symbol, in sorted position if the symbols are sorted.
func insertPair(pairs [][2]string, p [2]string) [][2]string {
	sorted := sort.SliceIsSorted(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
	i := len(pairs)
	if sorted {
		i = sort.Search(len(pairs), func(i int) bool { return pairs[i][0] > p[0] })
	}
	out := append([][2]string{}, pairs[:i]...)
	out = append(out, p)
	return append(out, pairs[i:]...)
}

// loadEdits returns the edits that make the document load name from
// label. ast is the document's syntax tree (possibly repaired; only the
// load statements at the top are used).
func loadEdits(d *document, ast *syntax.File, label, name string) []textEdit {
	loads := loadsOf(d.t, ast)
	for _, li := range loads {
		if li.label != label {
			continue
		}
		for _, p := range li.pairs {
			if p[0] == name {
				return nil
			}
		}
		text := renderLoad(label, insertPair(li.pairs, [2]string{name, name}), !li.oneLine)
		return []textEdit{{Range: d.t.rangeOf(li.start, li.end), NewText: text}}
	}
	text := renderLoad(label, [][2]string{{name, name}}, false) + "\n"
	for _, li := range loads {
		if labelKey(li.label) > labelKey(label) {
			off := d.t.lines[d.t.position(li.start).Line]
			return []textEdit{{Range: d.t.rangeOf(off, off), NewText: text}}
		}
	}
	if len(loads) > 0 {
		last := loads[len(loads)-1]
		line := d.t.position(last.end).Line + 1
		off := d.lineOffset(line)
		if line >= len(d.t.lines) && !strings.HasSuffix(d.t.src, "\n") {
			text = "\n" + strings.TrimSuffix(text, "\n")
		}
		return []textEdit{{Range: d.t.rangeOf(off, off), NewText: text}}
	}
	// No loads yet: after the module docstring, else at the top.
	if ast != nil && docstring(ast.Stmts) != "" {
		_, end := ast.Stmts[0].Span()
		off := d.lineOffset(int(end.Line))
		return []textEdit{{Range: d.t.rangeOf(off, off), NewText: "\n" + text}}
	}
	return []textEdit{{Range: d.t.rangeOf(0, 0), NewText: text + "\n"}}
}

// Organize imports.

// organizeLoads merges loads of the same label, drops symbols the file
// doesn't use, and sorts loads and symbols. It returns nil when the loads
// aren't one block at the top of the file (other statements or comments
// between them), or when nothing changes.
func organizeLoads(d *document, ast *syntax.File) []textEdit {
	loads := loadsOf(d.t, ast)
	if len(loads) == 0 {
		return nil
	}
	first, last := loads[0], loads[len(loads)-1]
	// Only loads and blank lines between the first and the last load.
	block := d.t.src[first.start:last.end]
	rest := block
	for _, li := range loads {
		rest = strings.Replace(rest, d.t.src[li.start:li.end], "", 1)
	}
	if strings.TrimSpace(rest) != "" {
		return nil
	}
	used := usedNames(ast)
	byLabel := map[string][][2]string{}
	var labels []string
	multi := map[string]bool{}
	for _, li := range loads {
		if _, ok := byLabel[li.label]; !ok {
			labels = append(labels, li.label)
			byLabel[li.label] = nil
		}
		if !li.oneLine {
			multi[li.label] = true
		}
		for _, p := range li.pairs {
			if used[p[0]] && !containsPair(byLabel[li.label], p) {
				byLabel[li.label] = append(byLabel[li.label], p)
			}
		}
	}
	sort.SliceStable(labels, func(i, j int) bool { return labelKey(labels[i]) < labelKey(labels[j]) })
	var parts []string
	for _, l := range labels {
		pairs := byLabel[l]
		if len(pairs) == 0 {
			continue
		}
		sort.SliceStable(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
		parts = append(parts, renderLoad(l, pairs, multi[l] && len(pairs) > 1))
	}
	text := strings.Join(parts, "\n")
	if text == block {
		return nil
	}
	end := last.end
	if text == "" && end < len(d.t.src) && d.t.src[end] == '\n' {
		end++ // drop the line
	}
	return []textEdit{{Range: d.t.rangeOf(first.start, end), NewText: text}}
}

func containsPair(ps [][2]string, p [2]string) bool {
	for _, q := range ps {
		if q == p {
			return true
		}
	}
	return false
}

// usedNames returns the identifiers a file uses outside load statements.
func usedNames(f *syntax.File) map[string]bool {
	used := map[string]bool{}
	for _, st := range f.Stmts {
		if _, ok := st.(*syntax.LoadStmt); ok {
			continue
		}
		syntax.Walk(st, func(n syntax.Node) bool {
			if id, ok := n.(*syntax.Ident); ok {
				used[id.Name] = true
			}
			return true
		})
	}
	return used
}

func loadTitle(label, name string) string {
	return fmt.Sprintf("Add load(%q, %q)", label, name)
}
