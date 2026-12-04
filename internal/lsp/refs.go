package lsp

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"piri.dev/piri/pkg/schema"
	"regexp"
	"sort"
	"strings"

	"go.starlark.net/syntax"
)

// References, rename and document highlight.
//
// A symbol is a Starlark name, identified by the file and scope that bind
// it, or a values field, identified by its package and values paths.
// References are found by resolving every occurrence of the name in the
// files that can see the symbol: for a values field, attribute and index
// expressions typed as that field (ctx.values.x, validate's argument),
// dict keys where values are expected (t.render(values = {...}),
// ctx.deps.<alias>.render) and the keys of the package's values files.

type symbol struct {
	name string
	// A Starlark name: the defining file, and the start of the node whose
	// scope binds it (zero for the module).
	file  string
	owner syntax.Position
	b     *binding
	// A values field: its package and values paths (several when a schema
	// fragment is used in several places). fields are its definitions in
	// the schema.
	scope  *scopeInfo
	paths  [][]string
	fields []schemaField
}

func (y *symbol) isValue() bool { return y.scope != nil }

func (y *symbol) same(z *symbol) bool {
	return y != nil && z != nil && y.name == z.name && y.file == z.file && y.owner.Line == z.owner.Line && y.owner.Col == z.owner.Col && y.scope == nil && z.scope == nil
}

func (y *symbol) hasPath(p []string) bool {
	for _, q := range y.paths {
		if equalPath(p, q) {
			return true
		}
	}
	return false
}

func equalPath(p, q []string) bool {
	if len(p) != len(q) {
		return false
	}
	for i := range p {
		if p[i] != q[i] {
			return false
		}
	}
	return true
}

// ref is an occurrence of a symbol.
type ref struct {
	path       string
	src        string
	start, end int  // byte offsets in src
	def        bool // a defining occurrence
	yamlKey    bool // a YAML key (quoted or not)
	// maybe: an attribute of the field's name on a value of unknown type
	// in the field's package (e.g. a function parameter holding values):
	// possibly a reference.
	maybe bool
	// Starlark occurrences.
	a      *analysis
	f      *starFile
	pos    syntax.Position
	str    bool            // the exported name of an aliased load: only the string changes
	callee bool            // the called function of a call
	caller *syntax.DefStmt // the innermost def holding the occurrence
}

// Symbols.

// symbolAt returns the symbol at a document offset, the analysis that
// found it, and the byte range of the occurrence.
func (s *Server) symbolAt(d *document, off int) (*analysis, *symbol, int, int) {
	switch kindOf(d.path) {
	case fileStar:
		if _, _, ok := stubFile(d.path); ok {
			return nil, nil, 0, 0
		}
		a := s.newAnalysis(s.modelFor(d.path))
		f := a.file(d.path)
		if f == nil || f.ast == nil {
			return nil, nil, 0, 0
		}
		y, start, end := a.symbolIn(f, off)
		return a, y, start, end
	case fileYAML:
		path, start, end, ok := keyAt(d, off)
		if !ok {
			return nil, nil, 0, 0
		}
		vf := s.classify(d.path, d.t.src)
		if vf == nil {
			return nil, nil, 0, 0
		}
		a := s.newAnalysis(vf.m)
		if v, ok := mustValues(a.valuesAt(vf, path)); ok {
			return a, a.valueSymbol(v), start, end
		}
	}
	return nil, nil, 0, 0
}

// symbolIn returns the symbol at byte offset off of a parsed file.
func (a *analysis) symbolIn(f *starFile, off int) (*symbol, int, int) {
	line, col := f.t.runePos(off)
	pos := syntax.MakePosition(nil, int32(line), int32(col))
	chain := enclosing(f.ast, pos)
	if len(chain) < 2 {
		return nil, 0, 0
	}
	node, parent := chain[len(chain)-1], chain[len(chain)-2]
	switch n := node.(type) {
	case *syntax.Ident:
		start, end := nodeOffsets(f, n)
		switch p := parent.(type) {
		case *syntax.DotExpr:
			if p.Name == n {
				if y := a.valueSymbol(a.attr(a.typeOf(f, p.X, 0), n.Name)); y != nil {
					return y, start, end
				}
				return nil, 0, 0
			}
		case *syntax.BinaryExpr:
			if p.Op == syntax.EQ && p.X == n && len(chain) >= 3 {
				if call, ok := chain[len(chain)-3].(*syntax.CallExpr); ok {
					return a.kwargSymbol(f, call, n), start, end
				}
			}
		case *syntax.LoadStmt:
			for i := range p.To {
				if p.From[i] == n {
					label, _ := p.Module.Value.(string)
					return a.exportSymbol(f, label, n.Name, 0), start, end
				}
				if p.To[i] == n {
					b, owner := a.lookupScope(f, n.Name, endOf(p))
					return a.symbolOf(b, owner, 0), start, end
				}
			}
		}
		b, owner := a.lookupScope(f, n.Name, n.NamePos)
		return a.symbolOf(b, owner, 0), start, end
	case *syntax.Literal:
		key, ok := n.Value.(string)
		if !ok {
			return nil, 0, 0
		}
		start, end, ok := stringOffsets(f, n)
		if !ok {
			return nil, 0, 0
		}
		if _, ok := parent.(*syntax.DictEntry); ok {
			if y := a.fieldSymbol(f, n); y != nil {
				return y, start, end
			}
		}
		var v typ
		switch p := parent.(type) {
		case *syntax.IndexExpr:
			if p.Y == n {
				v = a.index(a.typeOf(f, p.X, 0), key)
			}
		case *syntax.DictEntry:
			if p.Key == n && len(chain) >= 3 {
				v, _ = a.keyType(a.expected(f, chain, len(chain)-3), key)
			}
		}
		if y := a.valueSymbol(v); y != nil && y.name == key {
			return y, start, end
		}
	}
	return nil, 0, 0
}

// kwargSymbol is the symbol a keyword argument names: a field of a
// schema (s.object(), dict() of fields), or a parameter of a def.
func (a *analysis) kwargSymbol(f *starFile, call *syntax.CallExpr, id *syntax.Ident) *symbol {
	if y := a.fieldSymbol(f, id); y != nil {
		return y
	}
	if fn, ok := a.typeOf(f, call.Fn, 0).(*funcT); ok && fn.def != nil {
		for _, b := range paramBindings(fn.file, fn.def, fn.def.Params) {
			if b.name == id.Name {
				return a.symbolOf(b, fn.def, 0)
			}
		}
	}
	return nil
}

// fieldSymbol is the values field a node defines, if it is a schema field
// definition.
func (a *analysis) fieldSymbol(f *starFile, n syntax.Node) *symbol {
	for _, sc := range a.scopes(f) {
		for _, fd := range a.schemaFields(sc) {
			if fd.node == n {
				return a.valueSymbol(&valT{scope: sc, path: fd.path})
			}
		}
	}
	return nil
}

// scopes lists the packages whose schemas file f may be part of: its own,
// else every package of the model (a schema fragment in a library).
func (a *analysis) scopes(f *starFile) []*scopeInfo {
	if f.scope != nil && f.scope.schemaFile != "" {
		return []*scopeInfo{f.scope}
	}
	var out []*scopeInfo
	if a.m != nil {
		a.m.walk(func(sc *scopeInfo) { out = append(out, sc) })
	}
	return out
}

// symbolOf is the symbol a binding defines; owner is the node whose scope
// holds it.
func (a *analysis) symbolOf(b *binding, owner syntax.Node, depth int) *symbol {
	if b == nil || b.kind == bUniverse || b.file == nil || b.file.path == "" || depth > maxDepth {
		return nil
	}
	if b.kind == bLoad && b.load.From[b.index] == b.load.To[b.index] {
		// load("m", "x"): x is m's.
		label, _ := b.load.Module.Value.(string)
		return a.exportSymbol(b.file, label, b.name, depth+1)
	}
	y := &symbol{name: b.name, file: b.file.path, b: b}
	if owner != nil {
		y.owner, _ = owner.Span()
	}
	return y
}

// exportSymbol is the symbol name of the module label names.
func (a *analysis) exportSymbol(f *starFile, label, name string, depth int) *symbol {
	r := a.resolveLabel(f, label)
	if r.kind != modStar {
		return nil // @k8s, @crd, @std//schema: not renamable
	}
	return a.symbolOf(a.symbolBinding(r, name), nil, depth+1)
}

// valueSymbol is the symbol of a values field, with every path its schema
// definitions have.
// valueSymbol is the symbol of a values field of type t (a valT, or a
// valsT whose alternatives are fields of the same name and package).
func (a *analysis) valueSymbol(t typ) *symbol {
	alts := valueAlts(t)
	if len(alts) == 0 {
		return nil
	}
	var y *symbol
	defs := map[syntax.Node]bool{}
	for _, v := range alts {
		if v.scope == nil || len(v.path) == 0 {
			return nil
		}
		last := v.path[len(v.path)-1]
		if last == "[]" || last == "*" {
			return nil
		}
		if y == nil {
			y = &symbol{name: last, scope: v.scope}
		} else if y.name != last || y.scope != v.scope {
			return nil
		}
		found := false
		for _, fd := range a.schemaFields(v.scope) {
			if equalPath(fd.path, v.path) {
				defs[fd.node] = true
				found = true
			}
		}
		if !found {
			y.paths = append(y.paths, v.path)
		}
	}
	for _, fd := range a.schemaFields(y.scope) {
		if defs[fd.node] {
			y.fields = append(y.fields, fd)
			y.paths = append(y.paths, fd.path)
		}
	}
	return y
}

// Schema fields.

// schemaField is a field definition in a schema: a keyword argument of
// s.object() or dict(), or a string key of a dict of fields, and its
// values path.
type schemaField struct {
	f    *starFile
	node syntax.Node // *syntax.Ident or *syntax.Literal
	path []string
}

func (fd schemaField) offsets() (int, int, bool) {
	if lit, ok := fd.node.(*syntax.Literal); ok {
		return stringOffsets(fd.f, lit)
	}
	start, end := nodeOffsets(fd.f, fd.node)
	return start, end, true
}

// schemaFields lists the field definitions of a package's schema. It
// follows what schemas are built with: names bound to schema fragments
// (in the file or loaded), calls of defs that return them, and the dicts
// of fields that s.object(**fields) takes (dict literals, dict(), |,
// .update()). Dependencies (s.dep) are not followed.
func (a *analysis) schemaFields(sc *scopeInfo) []schemaField {
	if sc == nil || sc.schemaFile == "" {
		return nil
	}
	if a.fields == nil {
		a.fields = map[*scopeInfo][]schemaField{}
	}
	if out, ok := a.fields[sc]; ok {
		return out
	}
	w := &schemaWalker{a: a}
	f := a.file(filepath.Join(sc.dir, filepath.FromSlash(sc.schemaFile)))
	if f != nil && f.ast != nil {
		if b := choose(collect(f, f.ast.Stmts), "schema", syntax.Position{Line: 1 << 30}); b != nil && b.rhs != nil {
			w.schema(f, b.rhs, nil, 0)
		}
	}
	a.fields[sc] = w.out
	return w.out
}

type schemaWalker struct {
	a     *analysis
	out   []schemaField
	steps int
}

// maxSchemaSteps bounds the walk (schemas built by deep helper calls).
const maxSchemaSteps = 20000

func (w *schemaWalker) more(depth int) bool {
	w.steps++
	return depth <= maxDepth && w.steps <= maxSchemaSteps
}

func child(path []string, seg string) []string {
	return append(append([]string(nil), path...), seg)
}

// schema walks a schema expression.
func (w *schemaWalker) schema(f *starFile, e syntax.Expr, path []string, depth int) {
	if !w.more(depth) {
		return
	}
	a := w.a
	switch e := e.(type) {
	case *syntax.Ident:
		if bf, rhs := a.boundValue(f, e); rhs != nil {
			w.schema(bf, rhs, path, depth+1)
		}
	case *syntax.ParenExpr:
		w.schema(f, e.X, path, depth+1)
	case *syntax.CallExpr:
		dot, ok := e.Fn.(*syntax.DotExpr)
		if !ok {
			for _, ret := range a.calleeReturns(f, e) {
				w.schema(ret.f, ret.e, path, depth+1)
			}
			return
		}
		var positional []syntax.Expr
		for _, arg := range e.Args {
			if b, ok := arg.(*syntax.BinaryExpr); !ok || b.Op != syntax.EQ {
				positional = append(positional, arg)
			}
		}
		switch dot.Name.Name {
		case "object":
			for _, arg := range e.Args {
				switch arg := arg.(type) {
				case *syntax.BinaryExpr:
					if id, ok := arg.X.(*syntax.Ident); ok && arg.Op == syntax.EQ && !objectOptions[id.Name] && schemaExpr(arg.Y) {
						w.field(f, id, arg.Y, path, depth)
					}
				case *syntax.UnaryExpr:
					if arg.Op == syntax.STARSTAR {
						w.fields(f, arg.X, path, depth+1)
					}
				}
			}
		case "list":
			if len(positional) > 0 {
				w.schema(f, positional[0], child(path, "[]"), depth+1)
			}
		case "map":
			if len(positional) > 0 {
				w.schema(f, positional[0], child(path, "*"), depth+1)
			}
		case "one_of":
			for _, alt := range positional {
				w.schema(f, alt, path, depth+1)
			}
		}
	}
}

func (w *schemaWalker) field(f *starFile, n syntax.Node, value syntax.Expr, path []string, depth int) {
	var name string
	switch n := n.(type) {
	case *syntax.Ident:
		name = n.Name
	case *syntax.Literal:
		name, _ = n.Value.(string)
	}
	p := child(path, name)
	w.out = append(w.out, schemaField{f: f, node: n, path: p})
	w.schema(f, value, p, depth+1)
}

// fields walks an expression holding a dict of fields.
func (w *schemaWalker) fields(f *starFile, e syntax.Expr, path []string, depth int) {
	if !w.more(depth) {
		return
	}
	a := w.a
	switch e := e.(type) {
	case *syntax.Ident:
		bf, rhs := a.boundValue(f, e)
		if rhs != nil {
			w.fields(bf, rhs, path, depth+1)
		}
		// name.update(more), in the binding's file.
		if b := a.lookup(f, e.Name, e.NamePos); b != nil && b.file != nil && b.file.ast != nil {
			syntax.Walk(b.file.ast, func(n syntax.Node) bool {
				call, ok := n.(*syntax.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				dot, ok := call.Fn.(*syntax.DotExpr)
				if !ok || dot.Name.Name != "update" {
					return true
				}
				if x, ok := dot.X.(*syntax.Ident); ok && x.Name == e.Name {
					if xb := a.lookup(b.file, x.Name, x.NamePos); xb != nil && xb.id == b.id {
						w.fields(b.file, call.Args[0], path, depth+1)
					}
				}
				return true
			})
		}
	case *syntax.ParenExpr:
		w.fields(f, e.X, path, depth+1)
	case *syntax.BinaryExpr:
		if e.Op == syntax.PIPE || e.Op == syntax.PLUS {
			w.fields(f, e.X, path, depth+1)
			w.fields(f, e.Y, path, depth+1)
		}
	case *syntax.DictExpr:
		for _, entry := range e.List {
			ent := entry.(*syntax.DictEntry)
			if lit, ok := ent.Key.(*syntax.Literal); ok && lit.Token == syntax.STRING && schemaExpr(ent.Value) {
				w.field(f, lit, ent.Value, path, depth)
			}
		}
	case *syntax.CallExpr:
		if id, ok := e.Fn.(*syntax.Ident); ok && id.Name == "dict" {
			if b := a.lookup(f, id.Name, id.NamePos); b != nil && b.kind == bUniverse {
				for _, arg := range e.Args {
					switch arg := arg.(type) {
					case *syntax.BinaryExpr:
						if kid, ok := arg.X.(*syntax.Ident); ok && arg.Op == syntax.EQ && schemaExpr(arg.Y) {
							w.field(f, kid, arg.Y, path, depth)
						}
					case *syntax.UnaryExpr:
						if arg.Op == syntax.STARSTAR {
							w.fields(f, arg.X, path, depth+1)
						}
					default:
						w.fields(f, arg, path, depth+1)
					}
				}
				return
			}
		}
		for _, ret := range a.calleeReturns(f, e) {
			w.fields(ret.f, ret.e, path, depth+1)
		}
	}
}

// schemaExpr reports whether e may be a schema: a call, a name, or a
// parenthesized one.
func schemaExpr(e syntax.Expr) bool {
	switch e := e.(type) {
	case *syntax.CallExpr, *syntax.Ident:
		return true
	case *syntax.ParenExpr:
		return schemaExpr(e.X)
	}
	return false
}

// boundValue returns the value a name is assigned (following loads).
func (a *analysis) boundValue(f *starFile, id *syntax.Ident) (*starFile, syntax.Expr) {
	b := a.lookup(f, id.Name, id.NamePos)
	switch {
	case b == nil:
	case b.kind == bAssign && b.rhs != nil:
		return b.file, b.rhs
	case b.kind == bLoad:
		label, _ := b.load.Module.Value.(string)
		if sb := a.symbolBinding(a.resolveLabel(b.file, label), b.load.From[b.index].Name); sb != nil && sb.kind == bAssign && sb.rhs != nil {
			return sb.file, sb.rhs
		}
	}
	return nil, nil
}

type fileExpr struct {
	f *starFile
	e syntax.Expr
}

// calleeReturns returns the return values of the def a call calls.
func (a *analysis) calleeReturns(f *starFile, call *syntax.CallExpr) []fileExpr {
	fn, ok := a.typeOf(f, call.Fn, 0).(*funcT)
	if !ok || fn.def == nil || fn.file == nil {
		return nil
	}
	var out []fileExpr
	var visit func(stmts []syntax.Stmt)
	visit = func(stmts []syntax.Stmt) {
		for _, st := range stmts {
			switch st := st.(type) {
			case *syntax.ReturnStmt:
				if st.Result != nil {
					out = append(out, fileExpr{fn.file, st.Result})
				}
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
	return out
}

// objectOptions are the keyword arguments of s.object() that aren't
// fields.
var objectOptions = func() map[string]bool {
	out := map[string]bool{}
	for _, name := range schema.ObjectOptions() {
		out[name] = true
	}
	return out
}()

// Finding references.

// references lists the occurrences of a symbol. With only set, just that
// file is searched.
func (s *Server) references(a *analysis, y *symbol, only string) []ref {
	var out []ref
	if y.isValue() {
		out = s.valueRefs(a, y, only)
	} else {
		out = s.nameRefs(a, y, only)
	}
	// One per position (load("m", "x") visits x as both names).
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].path != out[j].path {
			return out[i].path < out[j].path
		}
		return out[i].start < out[j].start
	})
	var dedup []ref
	for _, r := range out {
		if n := len(dedup); n > 0 && dedup[n-1].path == r.path && dedup[n-1].start == r.start {
			dedup[n-1].def = dedup[n-1].def || r.def
			continue
		}
		dedup = append(dedup, r)
	}
	return dedup
}

// exported reports whether other files can refer to a name symbol: a
// global, or a parameter of a global def (keyword arguments).
func (y *symbol) exported() bool {
	if strings.HasPrefix(y.name, "_") && y.owner.Line == 0 {
		return false
	}
	if y.owner.Line == 0 {
		return true
	}
	d, ok := y.b.owner.(*syntax.DefStmt)
	return ok && y.b.kind == bParam && !strings.HasPrefix(d.Name.Name, "_") && y.owner.Col == 1
}

func (s *Server) nameRefs(a *analysis, y *symbol, only string) []ref {
	var files []string
	switch {
	case only != "":
		files = []string{only}
	case y.exported():
		files = s.candidates(a, ".star", y.name)
		if !containsString(files, y.file) {
			files = append(files, y.file)
		}
	default:
		files = []string{y.file}
	}
	var out []ref
	analyses := map[*model]*analysis{a.m: a}
	for _, p := range files {
		an := a
		if p != y.file && (a.m == nil || !a.m.contains(p)) {
			m := s.modelFor(p)
			if analyses[m] == nil {
				analyses[m] = s.newAnalysis(m)
			}
			an = analyses[m]
		}
		f := an.file(p)
		if f == nil || f.ast == nil {
			continue
		}
		out = append(out, an.nameRefsIn(f, y)...)
	}
	return out
}

func (a *analysis) nameRefsIn(f *starFile, y *symbol) []ref {
	var out []ref
	var stack []syntax.Node
	add := func(id *syntax.Ident, def, str bool) {
		start, end := nodeOffsets(f, id)
		r := ref{path: f.path, src: f.t.src, start: start, end: end, def: def, a: a, f: f, pos: id.NamePos, str: str}
		for i := len(stack) - 2; i >= 0; i-- {
			if d, ok := stack[i].(*syntax.DefStmt); ok && d.Name != id {
				r.caller = d
				break
			}
		}
		if call, ok := stack[len(stack)-2].(*syntax.CallExpr); ok && call.Fn == id {
			r.callee = true
		}
		out = append(out, r)
	}
	syntax.Walk(f.ast, func(n syntax.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		id, ok := n.(*syntax.Ident)
		if !ok || id.Name != y.name || len(stack) < 2 {
			return true
		}
		switch p := stack[len(stack)-2].(type) {
		case *syntax.DotExpr:
			if p.Name == id {
				return true // an attribute
			}
		case *syntax.BinaryExpr:
			if call, ok := stack[len(stack)-3].(*syntax.CallExpr); ok && p.Op == syntax.EQ && p.X == id {
				// A keyword argument: a parameter of the callee.
				if a.kwargSymbol(f, call, id).same(y) {
					add(id, false, false)
				}
				return true
			}
		case *syntax.LoadStmt:
			for i := range p.To {
				switch {
				case p.From[i] == id:
					label, _ := p.Module.Value.(string)
					if y.same(a.exportSymbol(f, label, id.Name, 0)) {
						add(id, false, p.To[i] != id)
					}
					return true
				case p.To[i] == id:
					b, owner := a.lookupScope(f, id.Name, endOf(p))
					if y.same(a.symbolOf(b, owner, 0)) {
						add(id, true, false)
					}
					return true
				}
			}
		}
		b, owner := a.lookupScope(f, id.Name, id.NamePos)
		if y.same(a.symbolOf(b, owner, 0)) {
			add(id, b.id == id, false)
		}
		return true
	})
	return out
}

func (s *Server) valueRefs(a *analysis, y *symbol, only string) []ref {
	var out []ref
	for _, fd := range y.fields {
		if only == "" || fd.f.path == only {
			if start, end, ok := fd.offsets(); ok {
				pos, _ := fd.node.Span()
				out = append(out, ref{path: fd.f.path, src: fd.f.t.src, start: start, end: end, def: true, a: a, f: fd.f, pos: pos})
			}
		}
	}
	var stars, yamls []string
	switch {
	case only == "":
		// Starlark: the packages of the model (the field's package and the
		// packages depending on it render it).
		var dirs []string
		if a.m != nil {
			a.m.walk(func(sc *scopeInfo) {
				if !within(cacheDir(), sc.dir) {
					dirs = append(dirs, sc.dir)
				}
			})
		}
		stars = s.filesIn(dirs, ".star", y.name)
		yamls = s.candidates(a, ".yaml", y.name)
		yamls = append(yamls, s.candidates(a, ".yml", y.name)...)
	case kindOf(only) == fileStar:
		stars = []string{only}
	case kindOf(only) == fileYAML:
		yamls = []string{only}
	}
	for _, p := range stars {
		f := a.file(p)
		if f != nil && f.ast != nil {
			out = append(out, a.valueRefsIn(f, y)...)
		}
	}
	for _, p := range yamls {
		src, ok := s.readFile(p)
		if !ok || !strings.Contains(src, y.name) {
			continue
		}
		vf := s.classify(p, src)
		if vf == nil || vf.scope == nil || vf.scope.dir != y.scope.dir {
			continue
		}
		out = append(out, s.newAnalysis(vf.m).yamlRefs(vf, p, src, y)...)
	}
	return out
}

func (a *analysis) valueRefsIn(f *starFile, y *symbol) []ref {
	var out []ref
	match := func(t typ) bool {
		for _, v := range valueAlts(t) {
			if v.scope != nil && v.scope.dir == y.scope.dir && y.hasPath(v.path) {
				return true
			}
		}
		return false
	}
	add := func(start, end int, pos syntax.Position) {
		out = append(out, ref{path: f.path, src: f.t.src, start: start, end: end, a: a, f: f, pos: pos})
	}
	var stack []syntax.Node
	syntax.Walk(f.ast, func(n syntax.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *syntax.DotExpr:
			if n.Name.Name != y.name {
				break
			}
			start, end := nodeOffsets(f, n.Name)
			if match(a.typeOf(f, n, 0)) {
				add(start, end, n.Name.NamePos)
			} else if f.scope != nil && f.scope.dir == y.scope.dir && a.typeOf(f, n.X, 0) == nil {
				add(start, end, n.Name.NamePos)
				out[len(out)-1].maybe = true
			}
		case *syntax.IndexExpr:
			if key, ok := literalString(n.Y); ok && key == y.name && match(a.typeOf(f, n, 0)) {
				if start, end, ok := stringOffsets(f, n.Y.(*syntax.Literal)); ok {
					add(start, end, n.Y.(*syntax.Literal).TokenPos)
				}
			}
		case *syntax.CallExpr:
			// s.error(".a.b", msg): a values path in a string.
			lit, ok := n.Fn.(*syntax.DotExpr)
			if !ok || lit.Name.Name != "error" || len(n.Args) == 0 || f.scope == nil || f.scope.dir != y.scope.dir || y.scope.schema == nil {
				break
			}
			arg, ok := n.Args[0].(*syntax.Literal)
			if !ok || !strings.Contains(lit2s(arg), y.name) {
				break
			}
			if fn, ok := a.typeOf(f, n.Fn, 0).(*funcT); !ok || fn.name != "s.error" {
				break
			}
			start, _, ok := stringOffsets(f, arg)
			if !ok {
				break
			}
			var t typ = &valT{s: y.scope.schema, scope: y.scope}
			for _, m := range pathSegRe.FindAllStringSubmatchIndex(lit2s(arg), -1) {
				seg, key := "", ""
				switch {
				case m[2] >= 0:
					seg = lit2s(arg)[m[2]:m[3]]
					key = seg
				case m[4] >= 0 && strings.HasPrefix(lit2s(arg)[m[4]:m[5]], `"`):
					key = strings.Trim(lit2s(arg)[m[4]:m[5]], `"`)
				}
				t = a.index(t, key)
				if seg == y.name && match(t) {
					add(start+m[2], start+m[3], arg.TokenPos)
				}
				if t == nil {
					break
				}
			}
		case *syntax.DictEntry:
			if key, ok := literalString(n.Key); ok && key == y.name && len(stack) >= 3 {
				t, _ := a.keyType(a.expected(f, stack, len(stack)-2), key)
				if match(t) {
					if start, end, ok := stringOffsets(f, n.Key.(*syntax.Literal)); ok {
						add(start, end, n.Key.(*syntax.Literal).TokenPos)
					}
				}
			}
		}
		return true
	})
	return out
}

// pathSegRe matches the segments of a values path: .name, [0], ["key"].
var pathSegRe = regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_\-]*)|\[([0-9]+|"[^"]*")\]`)

func lit2s(l *syntax.Literal) string {
	s, _ := l.Value.(string)
	return s
}

// yamlRefs finds the keys of a values file that are the field.
func (a *analysis) yamlRefs(vf *valuesFile, path, src string, y *symbol) []ref {
	var out []ref
	lines := strings.Split(src, "\n")
	off := 0
	for i, l := range lines {
		lineStart := off
		off += len(l) + 1
		yl := parseYAMLLine(strings.TrimRight(l, "\r"))
		if !yl.isKey || yl.key != y.name {
			continue
		}
		p := append(yamlPath(lines, i, yl.indent, yl.dashes, yl.indent+2*yl.dashes), yl.key)
		v, ok := mustValues(a.valuesAt(vf, p))
		if !ok || v.scope.dir != y.scope.dir || !y.hasPath(v.path) {
			continue
		}
		out = append(out, ref{path: path, src: src, start: lineStart + yl.keyCol, end: lineStart + yl.keyEnd, yamlKey: true})
	}
	return out
}

// Files.

// candidates lists the files with extension ext that contain word, under
// the workspace folders and the packages of the model.
func (s *Server) candidates(a *analysis, ext, word string) []string {
	dirs := append([]string(nil), s.roots...)
	if a.m != nil {
		a.m.walk(func(sc *scopeInfo) {
			if !within(cacheDir(), sc.dir) {
				dirs = append(dirs, sc.dir)
			}
		})
	}
	return s.filesIn(dirs, ext, word)
}

const maxSearchFiles = 5000

// filesIn lists the files with extension ext under dirs whose text holds
// word.
func (s *Server) filesIn(dirs []string, ext, word string) []string {
	sort.Strings(dirs)
	var out []string
	seen := map[string]bool{}
	n := 0
	for i, dir := range dirs {
		if i > 0 && within(dirs[i-1], dir) {
			dirs[i] = dirs[i-1] // covered by its parent
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if de.IsDir() {
				if name := de.Name(); p != dir && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.EqualFold(filepath.Ext(p), ext) || seen[p] {
				return nil
			}
			if n++; n > maxSearchFiles {
				return filepath.SkipAll
			}
			seen[p] = true
			if src, ok := s.readFile(p); ok && strings.Contains(src, word) {
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

func containsString(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Offsets.

func nodeOffsets(f *starFile, n syntax.Node) (int, int) {
	start, end := n.Span()
	return f.t.runeOffset(int(start.Line), int(start.Col)), f.t.runeOffset(int(end.Line), int(end.Col))
}

// stringOffsets returns the range of a string literal's content, if the
// source spells the value as is (no escapes).
func stringOffsets(f *starFile, lit *syntax.Literal) (int, int, bool) {
	s, ok := lit.Value.(string)
	if !ok {
		return 0, 0, false
	}
	raw := lit.Raw
	q := strings.IndexAny(raw, `"'`)
	if q < 0 {
		return 0, 0, false
	}
	n := 1
	if strings.HasPrefix(raw[q:], `"""`) || strings.HasPrefix(raw[q:], `'''`) {
		n = 3
	}
	if len(raw) < q+2*n || raw[q+n:len(raw)-n] != s {
		return 0, 0, false
	}
	start, _ := nodeOffsets(f, lit)
	return start + q + n, start + len(raw) - n, true
}

func endOf(n syntax.Node) syntax.Position {
	_, end := n.Span()
	return end
}

// Requests.

func (s *Server) referencesAt(d *document, pos Position, includeDecl bool) []Location {
	out := []Location{}
	a, y, _, _ := s.symbolAt(d, d.t.offset(pos))
	if y == nil {
		return out
	}
	texts := map[string]*text{}
	for _, r := range s.references(a, y, "") {
		if r.def && !includeDecl || r.maybe {
			continue
		}
		out = append(out, Location{URI: pathToURI(r.path), Range: s.refRange(texts, r)})
	}
	return out
}

func (s *Server) refRange(texts map[string]*text, r ref) Range {
	t := texts[r.path]
	if t == nil {
		t = newText(r.src, s.utf8)
		texts[r.path] = t
	}
	return t.rangeOf(r.start, r.end)
}

// Document highlight kinds.
const (
	highlightRead  = 2
	highlightWrite = 3
)

func (s *Server) highlights(d *document, pos Position) []documentHighlight {
	out := []documentHighlight{}
	a, y, _, _ := s.symbolAt(d, d.t.offset(pos))
	if y == nil {
		return out
	}
	for _, r := range s.references(a, y, d.path) {
		if r.path != d.path || r.maybe {
			continue
		}
		kind := highlightRead
		if r.def {
			kind = highlightWrite
		}
		out = append(out, documentHighlight{Range: d.t.rangeOf(r.start, r.end), Kind: kind})
	}
	return out
}

// Rename.

// renameError is a rename the server refuses; the client shows it.
type renameError string

func (e renameError) Error() string { return string(e) }

func (s *Server) prepareRename(d *document, pos Position) (*prepareRenameResult, error) {
	a, y, start, end := s.symbolAt(d, d.t.offset(pos))
	if err := s.renamable(a, y); err != nil {
		return nil, err
	}
	return &prepareRenameResult{Range: d.t.rangeOf(start, end), Placeholder: y.name}, nil
}

// renamable reports why a symbol can't be renamed, if it can't.
func (s *Server) renamable(a *analysis, y *symbol) error {
	switch {
	case y == nil:
		return renameError("Nothing to rename here: only names defined in your .star files and values fields can be renamed.")
	case y.isValue() && len(y.fields) == 0:
		return renameError(fmt.Sprintf("Can't find the schema definition of %q.", y.name))
	case y.isValue() && within(cacheDir(), y.scope.dir), !y.isValue() && within(cacheDir(), y.file):
		return renameError(fmt.Sprintf("%q is defined in @std or a registry package, which can't be edited.", y.name))
	}
	return nil
}

func (s *Server) rename(d *document, pos Position, newName string) (*workspaceEdit, error) {
	a, y, _, _ := s.symbolAt(d, d.t.offset(pos))
	if err := s.renamable(a, y); err != nil {
		return nil, err
	}
	if !identRe.MatchString(newName) || isKeyword(newName) || reserved[newName] {
		return nil, renameError(fmt.Sprintf("%q isn't a valid name.", newName))
	}
	refs := s.references(a, y, "")
	for _, r := range refs {
		if within(cacheDir(), r.path) {
			return nil, renameError(fmt.Sprintf("%q is used in %s, which can't be edited.", y.name, r.path))
		}
	}
	if err := s.renameConflict(a, y, refs, newName); err != nil {
		return nil, err
	}
	return s.renameEdit(refs, newName), nil
}

// maybeAnnotation marks the edits of possible references; the client asks
// before applying them (VS Code: the refactor preview).
const maybeAnnotation = "maybe"

func (s *Server) renameEdit(refs []ref, newName string) *workspaceEdit {
	texts := map[string]*text{}
	annotate := false
	for _, r := range refs {
		annotate = annotate || r.maybe && s.annotations
	}
	edit := &workspaceEdit{}
	if !annotate {
		edit.Changes = map[string][]textEdit{}
	} else {
		edit.ChangeAnnotations = map[string]changeAnnotation{maybeAnnotation: {
			Label:             "Possible references",
			Description:       "Attributes with the field's name on values of unknown type (e.g. function parameters).",
			NeedsConfirmation: true,
		}}
	}
	docs := map[string]int{}
	for _, r := range refs {
		if r.maybe && !s.annotations {
			continue // never applied without asking
		}
		uri := pathToURI(r.path)
		te := textEdit{Range: s.refRange(texts, r), NewText: newName}
		if r.yamlKey {
			te.NewText = yamlKey(newName)
		}
		if !annotate {
			edit.Changes[uri] = append(edit.Changes[uri], te)
			continue
		}
		i, ok := docs[uri]
		if !ok {
			i = len(edit.DocumentChanges)
			docs[uri] = i
			edit.DocumentChanges = append(edit.DocumentChanges, textDocumentEdit{TextDocument: versionedDoc{URI: uri}})
		}
		ae := annotatedEdit{textEdit: te}
		if r.maybe {
			ae.AnnotationID = maybeAnnotation
		}
		edit.DocumentChanges[i].Edits = append(edit.DocumentChanges[i].Edits, ae)
	}
	return edit
}

// renameConflict reports a new name that is already in use where the
// symbol is.
func (s *Server) renameConflict(a *analysis, y *symbol, refs []ref, newName string) error {
	if newName == y.name {
		return nil
	}
	if y.isValue() {
		for _, p := range y.paths {
			sibling := append(append([]string(nil), p[:len(p)-1]...), newName)
			for _, fd := range a.schemaFields(y.scope) {
				if equalPath(fd.path, sibling) {
					return renameError(fmt.Sprintf("The values already have a field %s.", displayPath(sibling)))
				}
			}
		}
		return nil
	}
	for _, r := range refs {
		if r.f == nil || r.str {
			continue
		}
		b := r.a.lookup(r.f, newName, r.pos)
		if b == nil {
			continue
		}
		if b.kind == bUniverse {
			return renameError(fmt.Sprintf("%q is a built-in; the new name would hide it.", newName))
		}
		line := 0
		if b.id != nil {
			line = int(b.id.NamePos.Line)
		}
		return renameError(fmt.Sprintf("%q is already defined (%s:%d).", newName, b.file.name, line))
	}
	return nil
}
