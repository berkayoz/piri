package lsp

import (
	"path"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/stdlib"
)

// starFile is a parsed Starlark file.
type starFile struct {
	path  string     // absolute path on disk ("" if none)
	name  string     // display name ("lib/web.star", "@std//names.star")
	scope *scopeInfo // the package the file belongs to; nil for @std and files outside packages
	std   bool
	t     *text
	ast   *syntax.File // nil when the file doesn't parse
	// an is the file's type analysis (checked), once analyzed.
	an       *eval.Analysis
	analyzed bool
}

// isSchema reports whether the file is its package's schema file.
func (f *starFile) isSchema() bool {
	return f.scope != nil && f.scope.schemaFile != "" && f.path == filepath.Join(f.scope.dir, filepath.FromSlash(f.scope.schemaFile))
}

// isTest reports whether the file is a test file of its package
// (tests/*_test.star).
func (f *starFile) isTest() bool {
	return f.scope != nil && strings.HasSuffix(f.path, "_test.star") && filepath.Dir(f.path) == filepath.Join(f.scope.dir, "tests")
}

// analysis answers one request. It caches parsed files for the request.
type analysis struct {
	s     *Server
	m     *model // nil for files outside packages
	files map[string]*starFile
	// mods caches the globals of loaded modules, by label.
	mods map[string]starlark.StringDict
	// fields caches the schema fields of packages (references).
	fields map[*scopeInfo][]schemaField
	// usesDepth bounds expectedByUses recursion.
	usesDepth int
}

func (s *Server) newAnalysis(m *model) *analysis {
	return &analysis{s: s, m: m, files: map[string]*starFile{}, mods: map[string]starlark.StringDict{}}
}

// file returns the parsed file at an absolute path (an open document's
// text, else the file on disk), or nil.
func (a *analysis) file(p string) *starFile {
	if f, ok := a.files[p]; ok {
		return f
	}
	src, ok := a.s.readFile(p)
	if !ok {
		a.files[p] = nil
		return nil
	}
	f := a.newFile(p, src)
	a.files[p] = f
	return f
}

func (a *analysis) newFile(p, src string) *starFile {
	f := &starFile{path: p, name: filepath.Base(p), t: newText(src, true)}
	if a.m != nil {
		f.scope = a.m.scopeFor(p)
		if f.scope != nil {
			if rel, err := filepath.Rel(f.scope.dir, p); err == nil {
				f.name = filepath.ToSlash(rel)
			}
		}
	}
	f.ast, _ = eval.FileOptions.Parse(f.name, src, 0)
	return f
}

// stdModule returns a parsed @std module.
func (a *analysis) stdModule(name string) *starFile {
	key := "@std//" + name
	if f, ok := a.files[key]; ok {
		return f
	}
	src, ok := stdlib.Source(name)
	if !ok {
		a.files[key] = nil
		return nil
	}
	f := &starFile{path: stdFile(name), name: key + ".star", std: true, t: newText(string(src), true)}
	f.ast, _ = eval.FileOptions.Parse(f.name, src, 0)
	a.files[key] = f
	return f
}

// Positions.

func before(p, q syntax.Position) bool {
	return p.Line < q.Line || p.Line == q.Line && p.Col < q.Col
}

// contains reports whether n's span contains p (end inclusive, so a
// cursor right after an identifier is on it).
func contains(n syntax.Node, p syntax.Position) bool {
	start, end := n.Span()
	return !before(p, start) && !before(end, p)
}

// enclosing returns the nodes whose span contains p, outermost first.
func enclosing(root syntax.Node, p syntax.Position) []syntax.Node {
	var path []syntax.Node
	syntax.Walk(root, func(n syntax.Node) bool {
		if n == nil {
			return false
		}
		if _, ok := n.(*syntax.File); !ok && !contains(n, p) {
			return false
		}
		if len(path) > 0 && path[len(path)-1] == n {
			return false // load("m", "x"): From and To share the Ident
		}
		path = append(path, n)
		return true
	})
	// Walk descends into every child containing p; siblings can't overlap,
	// so the nodes form one chain.
	return path
}

// Bindings.

type bindKind int

const (
	bUniverse bindKind = iota
	bParam
	bAssign
	bDef
	bLoad
	bFor
)

// binding is where a name is defined.
type binding struct {
	name  string
	kind  bindKind
	file  *starFile
	id    *syntax.Ident // the defining occurrence
	stmt  syntax.Node   // the defining statement (or clause)
	rhs   syntax.Expr   // bAssign: the value (nil when unpacked)
	def   *syntax.DefStmt
	owner syntax.Node // bParam: the DefStmt or LambdaExpr
	index int         // bParam: parameter index; bLoad: symbol index
	load  *syntax.LoadStmt
	iter  syntax.Expr // bFor: the iterated value (nil when unpacked)
}

// valid reports whether b is in effect at p: its statement ended before
// p, or p is inside the for loop or comprehension that binds it.
func (b *binding) validAt(p syntax.Position) bool {
	if b.stmt == nil {
		return true
	}
	if b.kind == bFor || b.kind == bParam || b.kind == bDef {
		return true
	}
	_, end := b.stmt.Span()
	return before(end, p)
}

// lookup resolves name at position p of file f.
func (a *analysis) lookup(f *starFile, name string, p syntax.Position) *binding {
	b, _ := a.lookupScope(f, name, p)
	return b
}

// lookupScope is lookup that also returns the node whose scope binds the
// name: a DefStmt, LambdaExpr or Comprehension, or nil for the module
// (and the universe).
func (a *analysis) lookupScope(f *starFile, name string, p syntax.Position) (*binding, syntax.Node) {
	if f == nil || f.ast == nil {
		if a.isPredeclared(f, name) {
			return &binding{name: name, kind: bUniverse, file: f}, nil
		}
		return nil, nil
	}
	chain := enclosing(f.ast, p)
	for i := len(chain) - 1; i >= 0; i-- {
		var bs []*binding
		switch n := chain[i].(type) {
		case *syntax.Comprehension:
			for _, c := range n.Clauses {
				if fc, ok := c.(*syntax.ForClause); ok {
					bs = append(bs, forBindings(f, fc, fc.Vars, fc.X)...)
				}
			}
		case *syntax.LambdaExpr:
			bs = paramBindings(f, n, n.Params)
		case *syntax.DefStmt:
			bs = append(paramBindings(f, n, n.Params), collect(f, n.Body)...)
		default:
			continue
		}
		if b := choose(bs, name, p); b != nil {
			return b, chain[i]
		}
	}
	if b := choose(collect(f, f.ast.Stmts), name, p); b != nil {
		return b, nil
	}
	if a.isPredeclared(f, name) {
		return &binding{name: name, kind: bUniverse, file: f}, nil
	}
	return nil, nil
}

// choose picks the binding of name in effect at p: the last one before
// p, else the first.
func choose(bs []*binding, name string, p syntax.Position) *binding {
	var first, last *binding
	for _, b := range bs {
		if b.name != name {
			continue
		}
		if first == nil {
			first = b
		}
		if b.validAt(p) && (last == nil || before(last.id.NamePos, b.id.NamePos)) {
			last = b
		}
	}
	if last != nil {
		return last
	}
	return first
}

func paramBindings(f *starFile, owner syntax.Node, params []syntax.Expr) []*binding {
	var out []*binding
	for i, p := range params {
		var id *syntax.Ident
		switch p := p.(type) {
		case *syntax.Ident:
			id = p
		case *syntax.BinaryExpr:
			id, _ = p.X.(*syntax.Ident)
		case *syntax.UnaryExpr:
			id, _ = p.X.(*syntax.Ident)
		}
		if id != nil {
			out = append(out, &binding{name: id.Name, kind: bParam, file: f, id: id, owner: owner, index: i})
		}
	}
	return out
}

func forBindings(f *starFile, stmt syntax.Node, vars, x syntax.Expr) []*binding {
	if id, ok := vars.(*syntax.Ident); ok {
		return []*binding{{name: id.Name, kind: bFor, file: f, id: id, stmt: stmt, iter: x}}
	}
	var out []*binding
	for _, id := range idents(vars) {
		out = append(out, &binding{name: id.Name, kind: bFor, file: f, id: id, stmt: stmt})
	}
	return out
}

// idents returns the identifiers of an assignment target.
func idents(e syntax.Expr) []*syntax.Ident {
	switch e := e.(type) {
	case *syntax.Ident:
		return []*syntax.Ident{e}
	case *syntax.TupleExpr:
		var out []*syntax.Ident
		for _, x := range e.List {
			out = append(out, idents(x)...)
		}
		return out
	case *syntax.ListExpr:
		var out []*syntax.Ident
		for _, x := range e.List {
			out = append(out, idents(x)...)
		}
		return out
	case *syntax.ParenExpr:
		return idents(e.X)
	}
	return nil
}

// collect returns the bindings made by statements (not inside nested defs).
func collect(f *starFile, stmts []syntax.Stmt) []*binding {
	var out []*binding
	for _, st := range stmts {
		switch st := st.(type) {
		case *syntax.AssignStmt:
			if st.Op != syntax.EQ {
				continue
			}
			if id, ok := st.LHS.(*syntax.Ident); ok {
				out = append(out, &binding{name: id.Name, kind: bAssign, file: f, id: id, stmt: st, rhs: st.RHS})
				continue
			}
			for _, id := range idents(st.LHS) {
				out = append(out, &binding{name: id.Name, kind: bAssign, file: f, id: id, stmt: st})
			}
		case *syntax.VarStmt:
			out = append(out, &binding{name: st.Name.Name, kind: bAssign, file: f, id: st.Name, stmt: st})
		case *syntax.TypeAliasStmt:
			out = append(out, &binding{name: st.Name.Name, kind: bAssign, file: f, id: st.Name, stmt: st})
		case *syntax.DefStmt:
			out = append(out, &binding{name: st.Name.Name, kind: bDef, file: f, id: st.Name, stmt: st, def: st})
		case *syntax.LoadStmt:
			for i, to := range st.To {
				out = append(out, &binding{name: to.Name, kind: bLoad, file: f, id: to, stmt: st, load: st, index: i})
			}
		case *syntax.IfStmt:
			out = append(out, collect(f, st.True)...)
			out = append(out, collect(f, st.False)...)
		case *syntax.ForStmt:
			out = append(out, forBindings(f, st, st.Vars, st.X)...)
			out = append(out, collect(f, st.Body)...)
		case *syntax.WhileStmt:
			out = append(out, collect(f, st.Body)...)
		}
	}
	return out
}

// visible lists the names visible at p, innermost first.
func (a *analysis) visible(f *starFile, p syntax.Position) []*binding {
	seen := map[string]bool{}
	var out []*binding
	add := func(bs []*binding) {
		for _, b := range bs {
			if !seen[b.name] {
				seen[b.name] = true
				out = append(out, choose(bs, b.name, p))
			}
		}
	}
	if f.ast != nil {
		chain := enclosing(f.ast, p)
		for i := len(chain) - 1; i >= 0; i-- {
			switch n := chain[i].(type) {
			case *syntax.Comprehension:
				for _, c := range n.Clauses {
					if fc, ok := c.(*syntax.ForClause); ok {
						add(forBindings(f, fc, fc.Vars, fc.X))
					}
				}
			case *syntax.LambdaExpr:
				add(paramBindings(f, n, n.Params))
			case *syntax.DefStmt:
				add(append(paramBindings(f, n, n.Params), collect(f, n.Body)...))
			}
		}
		add(collect(f, f.ast.Stmts))
	}
	return out
}

// Types.

const maxDepth = 24

// bindingType returns the type of the value a binding holds.
func (a *analysis) bindingType(b *binding, depth int) typ {
	if b == nil || depth > maxDepth {
		return nil
	}
	switch b.kind {
	case bUniverse:
		return a.predeclView(b.file, b.name)
	case bDef:
		return a.defType(b.file, b.def)
	case bLoad:
		label, _ := b.load.Module.Value.(string)
		return a.loadSymbol(b.file, label, b.load.From[b.index].Name, depth+1)
	}
	// Parameters and variables: the type the checker declared or
	// inferred.
	if t := a.checked(b.file).BindingType(b.id); t != nil {
		return a.view(t, b.name, 0)
	}
	switch b.kind {
	case bAssign:
		if b.rhs != nil {
			return a.typeOf(b.file, b.rhs, depth+1)
		}
	case bFor:
		if b.iter != nil {
			return a.elem(a.typeOf(b.file, b.iter, depth+1))
		}
	}
	return nil
}

// typeOf describes the type of expression e of file f, as the checker
// infers it.
func (a *analysis) typeOf(f *starFile, e syntax.Expr, depth int) typ {
	if depth > maxDepth || e == nil {
		return nil
	}
	switch e := e.(type) {
	case *syntax.Ident:
		return a.bindingType(a.lookup(f, e.Name, e.NamePos), depth+1)
	case *syntax.ParenExpr:
		return a.typeOf(f, e.X, depth+1)
	case *syntax.DotExpr:
		// Kind.type: the checker can't follow its path argument.
		if ct, ok := a.typeOf(f, e.X, depth+1).(*ctorT); ok && ct.crd != nil && e.Name.Name == "type" {
			return a.attr(ct, "type")
		}
		// The fields of values keep their schema path (references, hover).
		x := a.typeOf(f, e.X, depth+1)
		if v, ok := x.(*valT); ok {
			if t := a.attr(v, e.Name.Name); t != nil {
				return t
			}
		}
		if t := a.view(a.stType(f, e), dotName(e), 0); t != nil {
			return t
		}
		return a.attr(x, e.Name.Name)
	case *syntax.CallExpr:
		// Kind.type("spec.endpoints[]") is the constructor at that path.
		if fn, ok := a.typeOf(f, e.Fn, depth+1).(*funcT); ok && strings.HasSuffix(fn.name, ".type") {
			if ct, ok := fn.ret.(*ctorT); ok {
				return a.subCtor(ct, e)
			}
		}
		if t := a.view(a.stType(f, e), "", 0); t != nil {
			return t
		}
		// An unannotated def returns what its return statements return.
		if fn, ok := a.typeOf(f, e.Fn, depth+1).(*funcT); ok && fn.def != nil {
			return a.returnType(fn, depth+1)
		}
		return nil
	case *syntax.IndexExpr:
		key, _ := literalString(e.Y)
		x := a.typeOf(f, e.X, depth+1)
		if v, ok := x.(*valT); ok {
			if t := a.index(v, key); t != nil {
				return t
			}
		}
		if t := a.view(a.stType(f, e), "", 0); t != nil {
			return t
		}
		return a.index(x, key)
	}
	return a.view(a.stType(f, e), "", 0)
}

// dotName is the dotted name of x.y.z ("" if it isn't one).
func dotName(e syntax.Expr) string {
	switch e := e.(type) {
	case *syntax.Ident:
		return e.Name
	case *syntax.DotExpr:
		if x := dotName(e.X); x != "" {
			return x + "." + e.Name.Name
		}
	}
	return ""
}

// predeclView describes a name predeclared in file f.
func (a *analysis) predeclView(f *starFile, name string) typ {
	if a.m == nil || a.m.ev == nil {
		return &funcT{name: name, sig: name + "(...)", doc: starlarkDoc(name)}
	}
	es, file := a.evalScope(f)
	a.m.mu.Lock()
	t := a.m.ev.PredeclaredType(es, file, name)
	a.m.mu.Unlock()
	switch name {
	case "True", "False", "None":
		return &basicT{name: "constant"}
	}
	return a.view(t, name, 0)
}

// evalScope returns the evaluator's scope of f and its package-relative
// name (nil and the module name for @std files).
func (a *analysis) evalScope(f *starFile) (*eval.Scope, string) {
	if f == nil || a.m == nil {
		return nil, "x.star"
	}
	if f.std || f.scope == nil {
		return nil, strings.TrimPrefix(f.name, "@std//")
	}
	return a.m.scopes[f.scope], f.name
}

// isPredeclared reports whether name is predeclared in file f.
func (a *analysis) isPredeclared(f *starFile, name string) bool {
	if starlark.Universe.Has(name) {
		return true
	}
	for _, n := range a.predeclNames(f) {
		if n == name {
			return true
		}
	}
	return false
}

// predeclNames lists the names piri predeclares in file f (besides the
// Starlark built-ins).
func (a *analysis) predeclNames(f *starFile) []string {
	if a.m == nil || a.m.ev == nil {
		return []string{"base64", "duration", "hash", "json", "quantity", "semver", "struct", "warn", "yaml"}
	}
	es, file := a.evalScope(f)
	a.m.mu.Lock()
	defer a.m.mu.Unlock()
	if f != nil && !f.std && es == nil {
		return a.m.ev.PredeclaredNames(nil, file)
	}
	return a.m.ev.PredeclaredNames(es, file)
}

// moduleValues returns the globals of the module a load() label of file f
// names (run by the evaluator), or nil.
func (a *analysis) moduleValues(f *starFile, label string) starlark.StringDict {
	if a.m == nil || a.m.ev == nil {
		return nil
	}
	es, file := a.evalScope(f)
	key := label
	if es != nil {
		key = f.scope.dir + "\x00" + label
	}
	if g, ok := a.mods[key]; ok {
		return g
	}
	a.m.mu.Lock()
	g, _ := a.m.ev.Exports(es, file, label)
	a.m.mu.Unlock()
	a.mods[key] = g
	return g
}

// defType describes a def as a function.
func (a *analysis) defType(f *starFile, d *syntax.DefStmt) *funcT {
	fn := &funcT{name: d.Name.Name, def: d, file: f, doc: docstring(d.Body)}
	for _, p := range d.Params {
		for _, id := range idents(paramIdent(p)) {
			fn.params = append(fn.params, param{name: id.Name})
		}
	}
	fn.sig = "def " + d.Name.Name + "(" + f.sourceText(d.Lparen.Line, d.Lparen.Col+1, d.Rparen) + ")"
	if d.ResultType != nil {
		start, end := d.ResultType.Span()
		fn.sig += " -> " + f.sourceText(start.Line, start.Col, end)
	}
	// Declared types (and those the inference mode gives ctx, ...).
	if c := a.checked(f).FuncType(d); c != nil {
		names := c.ParamNames()
		for i := range fn.params {
			for j, n := range names {
				if n == fn.params[i].name {
					fn.params[i].t = a.view(c.ParamType(j), "", 1)
				}
			}
		}
		if d.ResultType != nil {
			fn.ret = a.view(c.ResultType(), "", 1)
		}
	}
	return fn
}

// sourceText is the text from line:col to end, on one line: parameter
// lists and types may span lines.
func (f *starFile) sourceText(line, col int32, end syntax.Position) string {
	text := f.t.src[f.t.runeOffset(int(line), int(col)):f.t.runeOffset(int(end.Line), int(end.Col))]
	text = strings.Join(strings.Fields(text), " ")
	return strings.TrimSuffix(strings.ReplaceAll(strings.ReplaceAll(text, "( ", "("), " )", ")"), ",")
}

func paramIdent(p syntax.Expr) syntax.Expr {
	switch p := p.(type) {
	case *syntax.BinaryExpr:
		return p.X
	case *syntax.UnaryExpr:
		return nil // *args, **kwargs: not keyword arguments
	}
	return p
}

// docstring returns the leading string literal of a body.
func docstring(stmts []syntax.Stmt) string {
	if len(stmts) == 0 {
		return ""
	}
	if es, ok := stmts[0].(*syntax.ExprStmt); ok {
		if lit, ok := es.X.(*syntax.Literal); ok && lit.Token == syntax.STRING {
			return dedent(lit.Value.(string))
		}
	}
	return ""
}

// dedent removes the common indentation of a docstring's later lines.
func dedent(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	indent := -1
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " \t"))
		if indent < 0 || n < indent {
			indent = n
		}
	}
	for i := 1; i < len(lines); i++ {
		if len(lines[i]) >= indent && indent > 0 {
			lines[i] = lines[i][indent:]
		}
	}
	return strings.Join(lines, "\n")
}

// returnType infers what a def returns from its return statements.
func (a *analysis) returnType(fn *funcT, depth int) typ {
	if depth > maxDepth {
		return nil
	}
	var found typ
	var visit func(stmts []syntax.Stmt)
	visit = func(stmts []syntax.Stmt) {
		for _, st := range stmts {
			if found != nil {
				return
			}
			switch st := st.(type) {
			case *syntax.ReturnStmt:
				found = a.typeOf(fn.file, st.Result, depth+1)
			case *syntax.IfStmt:
				visit(st.True)
				visit(st.False)
			case *syntax.ForStmt:
				visit(st.Body)
			case *syntax.WhileStmt:
				visit(st.Body)
			}
		}
	}
	visit(fn.def.Body)
	if b, ok := found.(*basicT); ok && (b == listT || b == dictT) {
		return nil // too vague to be useful
	}
	return found
}

// Modules.

type modKind int

const (
	modNone modKind = iota
	modK8s
	modCRD
	modSchema
	modLifecycle
	modStar
)

// moduleRef is what a load() label names.
type moduleRef struct {
	kind  modKind
	gv    string    // modK8s, modCRD
	path  string    // modStar: absolute file path
	file  *starFile // modStar
	scope *scopeInfo
}

// resolveLabel resolves a load() label used in file f.
func (a *analysis) resolveLabel(f *starFile, label string) moduleRef {
	switch {
	case strings.HasPrefix(label, "@k8s//"):
		return moduleRef{kind: modK8s, gv: strings.TrimPrefix(label, "@k8s//")}
	case strings.HasPrefix(label, "@crd//"):
		return moduleRef{kind: modCRD, gv: strings.TrimPrefix(label, "@crd//"), scope: f.scope}
	case strings.HasPrefix(label, "@std//"):
		name := strings.TrimSuffix(strings.TrimPrefix(label, "@std//"), ".star")
		return a.stdRef(name)
	case strings.HasPrefix(label, "//"):
		rel := path.Clean(strings.TrimPrefix(label, "//"))
		if f.std {
			return a.stdRef(strings.TrimSuffix(rel, ".star"))
		}
		dir := filepath.Dir(f.path)
		if f.scope != nil {
			dir = f.scope.dir
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		return moduleRef{kind: modStar, path: p, file: a.file(p), scope: f.scope}
	case strings.HasPrefix(label, "@"):
		if f.scope == nil {
			return moduleRef{}
		}
		repo, file := strings.TrimPrefix(label, "@"), "lib.star"
		if i := strings.Index(repo, "//"); i >= 0 {
			repo, file = repo[:i], repo[i+2:]
		}
		dep := f.scope.deps[repo]
		if dep == nil {
			return moduleRef{}
		}
		p := filepath.Join(dep.dir, filepath.FromSlash(path.Clean(file)))
		return moduleRef{kind: modStar, path: p, file: a.file(p), scope: dep}
	}
	return moduleRef{}
}

func (a *analysis) stdRef(name string) moduleRef {
	switch name {
	case "schema":
		return moduleRef{kind: modSchema}
	case "lifecycle":
		return moduleRef{kind: modLifecycle}
	}
	f := a.stdModule(name)
	if f == nil {
		return moduleRef{}
	}
	return moduleRef{kind: modStar, path: f.path, file: f}
}

// exports lists the names a module exports.
func (a *analysis) exports(r moduleRef) []item {
	var out []item
	switch r.kind {
	case modK8s:
		if a.m == nil || a.m.bundle == nil {
			return nil
		}
		for _, name := range sortedKeys(a.m.bundle.Module(r.gv)) {
			t := a.k8sCtor(r.gv, name)
			out = append(out, item{name: name, kind: kindClass, t: t, detail: "@k8s//" + r.gv, doc: ctorDoc(t)})
		}
	case modCRD:
		if r.scope == nil || r.scope.crdTypes == nil {
			return nil
		}
		for _, name := range sortedKeys(r.scope.crdTypes.Module(r.gv)) {
			t := a.crdCtor(r.scope, r.gv, name)
			out = append(out, item{name: name, kind: kindClass, t: t, detail: "@crd//" + r.gv, doc: ctorDoc(t)})
		}
	case modSchema, modLifecycle:
		label := "@std//schema"
		if r.kind == modLifecycle {
			label = "@std//lifecycle"
		}
		g := a.moduleValues(nil, label)
		for _, name := range g.Keys() {
			t := a.view(starlark.StarlarkType(g[name]), name, 0)
			it := item{name: name, kind: kindVariable, t: t}
			switch t := t.(type) {
			case *funcT:
				it.kind, it.detail, it.doc = kindFunction, t.sig, t.doc
			case *structT:
				it.kind, it.doc = kindModule, t.doc
			default:
				it.kind = kindClass // a type name
			}
			out = append(out, it)
		}
	case modStar:
		if r.file == nil || r.file.ast == nil {
			return nil
		}
		seen := map[string]bool{}
		for _, b := range collect(r.file, r.file.ast.Stmts) {
			if strings.HasPrefix(b.name, "_") || seen[b.name] || b.kind == bLoad {
				continue
			}
			seen[b.name] = true
			it := item{name: b.name, kind: kindVariable}
			if b.kind == bDef {
				fn := a.defType(r.file, b.def)
				it.kind, it.detail, it.doc, it.t = kindFunction, fn.sig, fn.doc, fn
			} else if isConst(b.name) {
				it.kind = kindConstant
			}
			out = append(out, it)
		}
	}
	return out
}

func isConst(name string) bool { return strings.ToUpper(name) == name }

// loadSymbol returns the type of symbol name of the module label loads.
func (a *analysis) loadSymbol(f *starFile, label, name string, depth int) typ {
	r := a.resolveLabel(f, label)
	if r.kind == modStar {
		if r.file == nil || r.file.ast == nil || strings.HasPrefix(name, "_") {
			return nil
		}
		end := syntax.Position{Line: 1 << 30}
		return a.bindingType(choose(collect(r.file, r.file.ast.Stmts), name, end), depth+1)
	}
	if v, ok := a.moduleValues(f, label)[name]; ok {
		return a.view(starlark.StarlarkType(v), name, 0)
	}
	return nil
}

// symbolBinding returns the binding of an exported name in a module file.
func (a *analysis) symbolBinding(r moduleRef, name string) *binding {
	if r.kind != modStar || r.file == nil || r.file.ast == nil {
		return nil
	}
	return choose(collect(r.file, r.file.ast.Stmts), name, syntax.Position{Line: 1 << 30})
}

func (a *analysis) k8sCtor(gv, name string) *ctorT {
	if a.m == nil || a.m.bundle == nil {
		return nil
	}
	td := a.m.bundle.Module(gv)[name]
	if td == nil {
		return nil
	}
	ref := a.m.defName[td]
	t := &ctorT{f: &types.Field{Kind: types.KindObject, Ref: ref}, name: name, module: "@k8s//" + gv}
	if a.m.docs != nil {
		t.d = a.m.docs.Types[ref]
	}
	return t
}

func (a *analysis) crdCtor(sc *scopeInfo, gv, name string) *ctorT {
	if sc == nil || sc.crdTypes == nil {
		return nil
	}
	td := sc.crdTypes.Module(gv)[name]
	if td == nil || td.GVK == nil {
		return nil
	}
	info := sc.crds[*td.GVK]
	t := &ctorT{f: &types.Field{Kind: types.KindObject, Obj: td}, name: name, module: "@crd//" + gv, crd: info}
	if info != nil {
		t.d = info.docs
	}
	if t.crd == nil {
		t.crd = &crdInfo{}
	}
	return t
}

// ctorDoc is the markdown docs of a constructor.
func ctorDoc(t *ctorT) string {
	if t == nil || t.d == nil {
		return ""
	}
	return t.d.Doc
}
