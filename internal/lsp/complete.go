package lsp

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"piri.dev/piri/pkg/eval"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/stdlib"
)

// starCompletion is the completion context in a Starlark file.
type starCompletion struct {
	a     *analysis
	doc   *document
	off   int
	f     *starFile     // the repaired file
	chain []syntax.Node // enclosing nodes of the marked node, outermost first
	st    scanState     // at the cursor, in the original text
}

func (s *Server) completeStar(doc *document, off int) []completionItem {
	m := s.modelFor(doc.path)
	a := s.newAnalysis(m)
	p := parseAt(doc.name(), doc.t.src, off, true)
	if p.ast == nil {
		return a.nameItems(nil, syntax.Position{}, doc, off)
	}
	f := a.newFile(doc.path, p.src)
	f.ast = p.ast
	a.files[doc.path] = f
	c := &starCompletion{a: a, doc: doc, off: off, f: f, chain: markNode(p.ast), st: scan(doc.t.src[:off])}
	if len(c.chain) == 0 {
		return nil
	}
	return c.items()
}

func (c *starCompletion) items() []completionItem {
	a := c.a
	n := c.chain[len(c.chain)-1]
	var parent syntax.Node
	if len(c.chain) > 1 {
		parent = c.chain[len(c.chain)-2]
	}
	switch n := n.(type) {
	case *syntax.Ident:
		switch p := parent.(type) {
		case *syntax.DotExpr:
			if p.Name == n {
				return c.identItems(a.attrs(a.typeOf(c.f, p.X, 0)))
			}
		case *syntax.LoadStmt:
			return c.loadSymbols(p)
		case *syntax.DictEntry:
			if p.Key == n {
				t := a.expected(c.f, c.chain, len(c.chain)-3)
				return c.keyItems(a.keys(t), true)
			}
		case *syntax.BinaryExpr:
			if p.Op == syntax.EQ && p.X == n && len(c.chain) > 2 {
				if call, ok := c.chain[len(c.chain)-3].(*syntax.CallExpr); ok {
					return c.kwargItems(call, false)
				}
			}
		case *syntax.CallExpr:
			if n != p.Fn {
				items := c.kwargItems(p, true)
				return append(items, a.nameItems(c.f, n.NamePos, c.doc, c.off)...)
			}
		case *syntax.DefStmt, *syntax.LambdaExpr:
			return nil // naming a parameter
		}
		if c.st.prev == "def" {
			return nil
		}
		return a.nameItems(c.f, n.NamePos, c.doc, c.off)
	case *syntax.Literal:
		return c.stringItems(n, parent)
	}
	return nil
}

// replaceRange is the range a completion replaces: the identifier or
// string content around the cursor.
func (c *starCompletion) replaceRange() Range {
	if c.st.inString {
		return c.stringRange()
	}
	start, end := wordAt(c.doc.t.src, c.off)
	return c.doc.t.rangeOf(start, end)
}

// stringRange is the content of the string literal at the cursor.
func (c *starCompletion) stringRange() Range {
	src := c.doc.t.src
	start := c.st.contentStart
	end := c.off
	if c.st.inString {
		for end < len(src) && src[end] != '\n' && !strings.HasPrefix(src[end:], c.st.quote) {
			end++
		}
	}
	return c.doc.t.rangeOf(start, end)
}

func toCompletion(it item, r Range, text string) completionItem {
	ci := completionItem{Label: it.name, Kind: it.kind, Detail: it.detail, SortText: it.sort + it.name, Deprecated: it.deprecated}
	if ci.Kind == 0 {
		ci.Kind = kindVariable
	}
	if it.doc != "" {
		ci.Documentation = &markupContent{Kind: "markdown", Value: it.doc}
	}
	if text == "" {
		text = it.name
	}
	ci.TextEdit = &textEdit{Range: r, NewText: text}
	if text != it.name {
		ci.FilterText = it.name
	}
	return ci
}

func (c *starCompletion) identItems(items []item) []completionItem {
	r := c.replaceRange()
	out := make([]completionItem, 0, len(items))
	for _, it := range items {
		out = append(out, toCompletion(it, r, ""))
	}
	return out
}

// kwargItems completes keyword argument names of a call ("name = ").
func (c *starCompletion) kwargItems(call *syntax.CallExpr, insertEq bool) []completionItem {
	t := c.a.typeOf(c.f, call.Fn, 0)
	used := map[string]bool{}
	for _, arg := range call.Args {
		if b, ok := arg.(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
			if id, ok := b.X.(*syntax.Ident); ok && !strings.Contains(id.Name, cursorMark) {
				used[id.Name] = true
			}
		}
	}
	r := c.replaceRange()
	var out []completionItem
	for _, it := range c.a.kwargs(t) {
		if used[it.name] || isKeyword(it.name) || reserved[it.name] {
			continue // a keyword can't be a keyword argument; set it in a dict
		}
		text := ""
		if insertEq {
			text = it.name + " = "
		}
		it.kind = kindField
		ci := toCompletion(it, r, text)
		ci.SortText = "0" + ci.SortText
		out = append(out, ci)
	}
	return out
}

// keyItems completes the keys of a dict literal. quote adds the quotes and
// the colon (the cursor isn't inside a string yet).
func (c *starCompletion) keyItems(items []item, quote bool) []completionItem {
	r := c.replaceRange()
	if !quote {
		r = c.stringRange()
	}
	used := c.usedKeys()
	var out []completionItem
	for _, it := range items {
		if used[it.name] {
			continue
		}
		text := it.name
		if quote {
			text = `"` + it.name + `": `
		}
		out = append(out, toCompletion(it, r, text))
	}
	return out
}

// usedKeys returns the keys already present in the dict literal around
// the cursor.
func (c *starCompletion) usedKeys() map[string]bool {
	used := map[string]bool{}
	for i := len(c.chain) - 1; i >= 0; i-- {
		d, ok := c.chain[i].(*syntax.DictExpr)
		if !ok {
			continue
		}
		for _, e := range d.List {
			if lit, ok := e.(*syntax.DictEntry).Key.(*syntax.Literal); ok {
				if k, ok := lit.Value.(string); ok && !strings.Contains(k, cursorMark) {
					used[k] = true
				}
			}
		}
		break
	}
	return used
}

// nameItems completes names visible at p, plus keywords.
func (a *analysis) nameItems(f *starFile, p syntax.Position, doc *document, off int) []completionItem {
	start, end := wordAt(doc.t.src, off)
	r := doc.t.rangeOf(start, end)
	var out []completionItem
	seen := map[string]bool{}
	if f != nil {
		for _, b := range a.visible(f, p) {
			if strings.Contains(b.name, cursorMark) {
				continue
			}
			seen[b.name] = true
			it := item{name: b.name, kind: kindVariable}
			switch b.kind {
			case bDef:
				fn := a.defType(f, b.def)
				it.kind, it.detail, it.doc = kindFunction, fn.sig, fn.doc
			case bLoad:
				it.detail = "load(" + strings.TrimSpace(b.load.Module.Raw) + ")"
				switch t := a.bindingType(b, 0).(type) {
				case *ctorT:
					it.kind, it.doc = kindClass, ctorDoc(t)
				case *funcT:
					it.kind, it.detail, it.doc = kindFunction, t.sig, t.doc
				case *structT:
					it.kind, it.doc = kindModule, t.doc
				}
			case bParam:
				it.detail = "parameter"
			}
			if isConst(b.name) && it.kind == kindVariable {
				it.kind = kindConstant
			}
			ci := toCompletion(it, r, "")
			ci.SortText = "0" + b.name
			out = append(out, ci)
		}
	}
	for _, name := range append(starlark.Universe.Keys(), a.predeclNames(f)...) {
		if seen[name] {
			continue
		}
		seen[name] = true
		it := item{name: name, kind: kindFunction}
		switch t := a.predeclView(f, name).(type) {
		case *funcT:
			it.detail, it.doc = t.sig, t.doc
		case *structT:
			it.kind, it.doc = kindModule, t.doc
		case *basicT:
			it.kind = kindConstant
		case nil:
			it.kind = kindClass // a type name (Any, Ctx, ...)
		}
		ci := toCompletion(it, r, "")
		ci.SortText = "1" + name
		out = append(out, ci)
	}
	for _, k := range keywords {
		ci := toCompletion(item{name: k, kind: kindKeyword}, r, "")
		ci.SortText = "2" + k
		out = append(out, ci)
	}
	if prefix := doc.t.src[start:off]; prefix != "" && f != nil {
		out = append(out, a.autoImports(f, doc, prefix, r, seen)...)
	}
	return out
}

// maxAutoImports bounds the auto-import completions of one request; the
// list is marked incomplete, so typing more letters asks again.
const maxAutoImports = 100

// autoImports completes names that aren't loaded yet, with the edit that
// adds their load().
func (a *analysis) autoImports(f *starFile, doc *document, prefix string, r Range, seen map[string]bool) []completionItem {
	q := strings.ToLower(prefix)
	var cands []importCand
	for _, c := range a.importCandidates(f) {
		name := strings.ToLower(c.name)
		if !seen[c.name] && name[0] == q[0] && fuzzy(name, q) {
			cands = append(cands, c)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		pi, pj := strings.HasPrefix(strings.ToLower(cands[i].name), q), strings.HasPrefix(strings.ToLower(cands[j].name), q)
		if pi != pj {
			return pi
		}
		if cands[i].rank != cands[j].rank {
			return cands[i].rank < cands[j].rank
		}
		if cands[i].sort != cands[j].sort {
			return cands[i].sort < cands[j].sort
		}
		return cands[i].name < cands[j].name
	})
	if len(cands) > maxAutoImports {
		cands = cands[:maxAutoImports]
	}
	var out []completionItem
	for i, c := range cands {
		it := c.item
		it.detail = "load(\"" + c.label + "\")"
		ci := toCompletion(it, r, "")
		ci.SortText = fmt.Sprintf("3%03d", i)
		ci.AdditionalTextEdits = loadEdits(doc, f.ast, c.label, c.name)
		out = append(out, ci)
	}
	return out
}

// String literals.

func (c *starCompletion) stringItems(lit *syntax.Literal, parent syntax.Node) []completionItem {
	a := c.a
	switch p := parent.(type) {
	case *syntax.LoadStmt:
		if p.Module == lit {
			return c.labelItems()
		}
	case *syntax.DictEntry:
		dictIdx := len(c.chain) - 3
		if p.Key == lit {
			return c.keyItems(a.keys(a.expected(c.f, c.chain, dictIdx)), false)
		}
		return c.valueItems(a.expected(c.f, c.chain, len(c.chain)-1))
	case *syntax.BinaryExpr:
		if p.Op == syntax.EQ && p.Y == lit {
			return c.valueItems(a.expected(c.f, c.chain, len(c.chain)-1))
		}
	case *syntax.IndexExpr:
		if p.Y == lit {
			return c.keyItems(a.keys(a.indexable(a.typeOf(c.f, p.X, 0))), false)
		}
	case *syntax.ListExpr:
		return c.valueItems(a.expected(c.f, c.chain, len(c.chain)-1))
	case *syntax.CallExpr:
		for i, arg := range p.Args {
			if arg == lit {
				return c.argItems(p, i)
			}
		}
	}
	return nil
}

// indexable turns a values s.k8s field into its Kubernetes type, whose
// keys can be indexed.
func (a *analysis) indexable(t typ) typ {
	if v, ok := t.(*valT); ok && v.s.Kind == schema.K8s {
		return &k8sT{f: v.s.K8sField, d: a.k8sDocs(v.s.K8sField, nil)}
	}
	return t
}

// valueItems completes a string value of an expected type (enums).
func (c *starCompletion) valueItems(t typ) []completionItem {
	var vals []string
	switch t := t.(type) {
	case *k8sT:
		vals = enumValues(t)
	case *valT:
		for _, v := range t.s.EnumValues {
			if s, ok := v.(string); ok {
				vals = append(vals, s)
			}
		}
	}
	r := c.stringRange()
	var out []completionItem
	for _, v := range vals {
		out = append(out, toCompletion(item{name: v, kind: kindValue}, r, ""))
	}
	return out
}

// argItems completes string arguments of calls piri knows.
func (c *starCompletion) argItems(call *syntax.CallExpr, i int) []completionItem {
	a := c.a
	t, _ := a.typeOf(c.f, call.Fn, 0).(*funcT)
	if t == nil {
		return nil
	}
	r := c.stringRange()
	var names []string
	kind := kindValue
	switch t.name {
	case "s.k8s":
		if a.m == nil || a.m.bundle == nil {
			return nil
		}
		if i == 0 {
			names, kind = a.m.bundle.Modules(), kindModule
		} else if gv := stringArg(call, 0); i == 1 && gv != "" {
			var items []item
			for _, name := range sortedKeys(a.m.bundle.Module(gv)) {
				ct := a.k8sCtor(gv, name)
				items = append(items, item{name: name, kind: kindClass, doc: ctorDoc(ct)})
			}
			return itemsTo(items, r)
		}
	case "s.crd":
		sc := c.f.scope
		if sc == nil || sc.crdTypes == nil {
			return nil
		}
		if i == 0 {
			names, kind = sc.crdTypes.Modules(), kindModule
		} else if gv := stringArg(call, 0); i == 1 && gv != "" {
			names, kind = sortedKeys(sc.crdTypes.Module(gv)), kindClass
		}
	case "s.dep":
		if sc := c.f.scope; sc != nil && i == 0 {
			for _, alias := range sc.aliases {
				if !sc.deps[alias].library {
					names = append(names, alias)
				}
			}
			kind = kindModule
		}
	case "ctx.kube.has":
		if a.m != nil && i == 0 {
			names = a.m.apis
		}
	case "ctx.files.read", "ctx.files.read_bytes", "ctx.files.glob":
		if sc := c.f.scope; sc != nil && i == 0 {
			names, kind = packageFiles(sc.dir, "files"), kindFile
		}
	default:
		if strings.HasSuffix(t.name, ".type") && i == 0 {
			if ct, ok := t.ret.(*ctorT); ok {
				names, kind = a.typePaths(&k8sT{f: ct.f, d: ct.d}, "", 0), kindField
			}
		}
	}
	var out []completionItem
	for _, n := range names {
		out = append(out, toCompletion(item{name: n, kind: kind}, r, ""))
	}
	return out
}

func itemsTo(items []item, r Range) []completionItem {
	out := make([]completionItem, 0, len(items))
	for _, it := range items {
		out = append(out, toCompletion(it, r, ""))
	}
	return out
}

func stringArg(call *syntax.CallExpr, i int) string {
	if i >= len(call.Args) {
		return ""
	}
	if lit, ok := call.Args[i].(*syntax.Literal); ok {
		s, _ := lit.Value.(string)
		return s
	}
	return ""
}

// typePaths lists the field paths of nested object types, for Kind.type().
func (a *analysis) typePaths(t *k8sT, prefix string, depth int) []string {
	if depth > 6 {
		return nil
	}
	td := a.objDef(t.f)
	if td == nil {
		return nil
	}
	var out []string
	for _, name := range sortedKeys(td.Fields) {
		if name == "metadata" || name == "status" || name == "apiVersion" || name == "kind" {
			continue
		}
		c, _ := a.k8sChild(t, name)
		p := prefix + name
		for c.f.Kind == types.KindArray || c.f.Kind == types.KindMap {
			c = &k8sT{f: c.f.Items, d: a.k8sDocs(c.f.Items, c.d)}
			p += "[]"
		}
		if c.f.Kind == types.KindObject && c.f.Obj != nil {
			out = append(out, p)
			out = append(out, a.typePaths(c, p+".", depth+1)...)
		}
	}
	return out
}

// packageFiles lists the files under dir/sub, as package-relative paths.
func packageFiles(dir, sub string) []string {
	var out []string
	root := filepath.Join(dir, sub)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || len(out) >= 1000 {
			return nil
		}
		if rel, err := filepath.Rel(dir, p); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// load() labels and symbols.

func (c *starCompletion) labelItems() []completionItem {
	a := c.a
	r := c.stringRange()
	var out []completionItem
	add := func(label, detail string, kind int) {
		out = append(out, toCompletion(item{name: label, kind: kind, detail: detail}, r, ""))
	}
	for _, n := range append(stdlib.Names(), "schema", "lifecycle") {
		add("@std//"+n, stdDoc(n), kindModule)
	}
	if a.m != nil && a.m.bundle != nil {
		for _, gv := range a.m.bundle.Modules() {
			add("@k8s//"+gv, "Kubernetes "+a.m.minor+" types", kindModule)
		}
	}
	sc := c.f.scope
	if sc != nil {
		if sc.crdTypes != nil {
			for _, gv := range sc.crdTypes.Modules() {
				add("@crd//"+gv, "CRD kinds", kindModule)
			}
		}
		for _, alias := range sc.aliases {
			dep := sc.deps[alias]
			for _, f := range packageStarFiles(dep.dir) {
				add("@"+alias+"//"+f, dep.label, kindFile)
			}
		}
		if !c.f.isSchema() {
			for _, f := range packageStarFiles(sc.dir) {
				if filepath.Join(sc.dir, filepath.FromSlash(f)) != c.f.path {
					add("//"+f, "package file", kindFile)
				}
			}
		}
	} else if c.f.path != "" {
		for _, f := range packageStarFiles(filepath.Dir(c.f.path)) {
			if filepath.Join(filepath.Dir(c.f.path), filepath.FromSlash(f)) != c.f.path {
				add("//"+f, "file", kindFile)
			}
		}
	}
	return out
}

// packageStarFiles lists the .star files of a package that can be loaded
// (not tests).
func packageStarFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || rel == "tests" || rel == "files" || rel == "crds") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(rel, ".star") && len(out) < 500 {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func (c *starCompletion) loadSymbols(ld *syntax.LoadStmt) []completionItem {
	label, _ := ld.Module.Value.(string)
	r := c.stringRange()
	loaded := map[string]bool{}
	for _, f := range ld.From {
		if !strings.Contains(f.Name, cursorMark) {
			loaded[f.Name] = true
		}
	}
	var out []completionItem
	for _, it := range c.a.exports(c.a.resolveLabel(c.f, label)) {
		if !loaded[it.name] {
			out = append(out, toCompletion(it, r, ""))
		}
	}
	return out
}

// stdDoc is the first line of an @std module's docstring.
func stdDoc(name string) string {
	switch name {
	case "schema":
		return "The values schema DSL (s)"
	case "lifecycle":
		return "Lifecycle phases (phase)"
	}
	src, ok := stdlib.Source(name)
	if !ok {
		return ""
	}
	f, err := eval.FileOptions.Parse(name, src, 0)
	if err != nil {
		return ""
	}
	d := docstring(f.Stmts)
	if i := strings.IndexByte(d, '\n'); i >= 0 {
		d = d[:i]
	}
	return d
}
