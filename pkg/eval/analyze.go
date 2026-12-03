package eval

import (
	"errors"
	"fmt"
	"strings"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/stdlib"
)

// Analysis is the static view of a file, for tools (piri lint, the
// language server): its type errors as piri reports them, and the types
// of its expressions.
type Analysis struct {
	// Errors are the static errors of the file as piri reports them
	// before running it ("types" diagnostics, or a syntax or resolution
	// error). They are nil when a load failed (running the file reports
	// that, and LoadErr has it).
	Errors diag.List
	// LoadErr is the first load that failed, if any.
	LoadErr error

	file   *syntax.File // the text analyzed for types, in inference mode
	nodes  map[nodeKey]syntax.Node
	table  *types.Table
	module types.Module
}

// nodeKey identifies a node of a parse by its kind and span, so that the
// nodes of another parse of the same text map to the analyzed ones.
type nodeKey struct {
	kind                       string
	line, col, endLine, endCol int32
}

func keyOf(n syntax.Node) nodeKey {
	start, end := n.Span()
	return nodeKey{fmt.Sprintf("%T", n), start.Line, start.Col, end.Line, end.Col}
}

// node returns the analyzed node corresponding to n, a node of another
// parse of the analyzed text, or nil.
func (a *Analysis) node(n syntax.Node) syntax.Node {
	if a == nil || a.file == nil {
		return nil
	}
	if a.nodes == nil {
		a.nodes = map[nodeKey]syntax.Node{}
		syntax.Walk(a.file, func(m syntax.Node) bool {
			if m == nil {
				return false
			}
			if _, ok := a.nodes[keyOf(m)]; !ok {
				a.nodes[keyOf(m)] = m
			}
			return true
		})
	}
	return a.nodes[keyOf(n)]
}

// Type returns the static type of expression e, of a parse of the
// analyzed text, or nil if it is unknown (Any).
func (a *Analysis) Type(e syntax.Expr) (t types.Type) {
	if a == nil || a.table == nil {
		return nil
	}
	x, ok := a.node(e).(syntax.Expr)
	if !ok {
		return nil
	}
	defer func() {
		if recover() != nil {
			t = nil // an expression the checker didn't resolve
		}
	}()
	t, _ = types.InferType(x, a.table, a.module)
	if t == types.Any {
		return nil
	}
	return t
}

// FuncType returns the type of a def statement of a parse of the
// analyzed text (its declared parameter and result types, Any where not
// annotated), or nil.
func (a *Analysis) FuncType(d *syntax.DefStmt) types.CallableType {
	if a == nil || a.table == nil {
		return nil
	}
	x, ok := a.node(d).(*syntax.DefStmt)
	if !ok {
		return nil
	}
	fn, ok := x.Function.(*resolve.Function)
	if !ok {
		return nil
	}
	return a.table.FuncType(fn)
}

// BindingType returns the type of the variable or parameter that an
// identifier (of a parse of the analyzed text) binds or refers to,
// declared or inferred, or nil.
func (a *Analysis) BindingType(id *syntax.Ident) types.Type {
	if a == nil || a.table == nil {
		return nil
	}
	x, ok := a.node(id).(*syntax.Ident)
	if !ok {
		return nil
	}
	b, ok := x.Binding.(*resolve.Binding)
	if !ok || b == nil {
		return nil
	}
	if t := a.table.BindingType(b); t != nil && t != types.Any {
		return t
	}
	return nil
}

// Analyze checks a file of scope s (s nil: an @std module, file its
// name) with source src, without running it. The modules it loads run
// (from disk), as they do before a file runs.
//
// text, if not nil, is the text whose expressions Type describes: src,
// or a repaired copy of it (an editor's buffer during completion).
// Analyze checks it in an inference mode, which treats every def as
// typed, so that variables in unannotated code get the types of their
// first assignments; it gives unannotated parameters named ctx the type
// Ctx, the first parameter of validate in the schema file the type
// Values, and that of test_* functions in test files the type T. The
// errors of this mode are not reported: Errors has those of src as is.
func (e *Evaluator) Analyze(s *Scope, file string, src, text []byte) (res *Analysis) {
	res = &Analysis{}
	name, predecl := file, e.stdDecl
	if s != nil {
		name = s.Filename(file)
		predecl = e.predeclFor(s, file)
		if file == s.SchemaFile() {
			// Analysis happens after the schema has run.
			if sch, _, err := e.Schema(s); err == nil && sch != nil {
				predecl = withTypes(e.genericDecl, GenericCtx, schema.ValuesTypeOf(sch))
			}
		}
	} else {
		name = "@std//" + strings.TrimSuffix(file, ".star") + ".star"
	}
	defer func() {
		if r := recover(); r != nil {
			res.table = nil
			res.Errors = append(res.Errors, diag.New("types", fmt.Sprintf("internal error analyzing %s: %v", name, r)))
		}
	}()

	// The file as piri checks it.
	var mods map[string]starlark.StringDict
	if orig, err := FileOptions.Parse(name, src, 0); err != nil {
		res.Errors = e.staticErrors(err)
	} else {
		var loadErr error
		mods, loadErr = e.preloadAll(orig, name)
		res.LoadErr = loadErr
		if loadErr == nil {
			loader := func(m string) (types.LoadableModule, error) { return starlark.LoadableModule(mods[m]), nil }
			if err := e.check(orig, predecl, loader); err != nil {
				res.Errors = e.staticErrors(err)
			}
		}
	}

	// The text the types are reported for, in inference mode.
	if text == nil {
		return res
	}
	f, err := FileOptions.Parse(name, text, 0)
	if err != nil {
		return res
	}
	if mods == nil {
		mods, _ = e.preloadAll(f, name)
	}
	inferMode(f, s, file)
	loader := func(m string) (types.LoadableModule, error) {
		if g, ok := mods[m]; ok && g != nil {
			return starlark.LoadableModule(g), nil
		}
		return untypedModule{}, nil
	}
	isPredeclared := predecl.Has
	// Names that don't resolve (while typing) become Any, so the rest of
	// the file still has types.
	if err := resolve.File(f, isPredeclared, isUniversal); err != nil {
		el, ok := err.(resolve.ErrorList)
		if !ok {
			return res
		}
		undefined := map[string]bool{}
		for _, re := range el {
			if n, ok := strings.CutPrefix(re.Msg, "undefined: "); ok {
				undefined[n] = true
			}
		}
		if len(undefined) == 0 {
			return res
		}
		clearResolution(f)
		isPredeclared = func(n string) bool { return predecl.Has(n) || undefined[n] }
		if resolve.File(f, isPredeclared, isUniversal) != nil {
			return res
		}
	}
	res.module = starlark.TypeModule(predecl)
	res.table = types.Tag(f, res.module, loader)
	types.Check(f, res.table, res.module)
	res.file = f
	return res
}

// staticErrors converts the errors of check (and parse errors) into
// located diagnostics.
func (e *Evaluator) staticErrors(err error) diag.List {
	var l diag.List
	if errors.As(err, &l) {
		return l
	}
	at := func(pos syntax.Position, msg string) *diag.Diagnostic {
		d := diag.New("eval", msg)
		d.Location, d.Excerpt = e.Locate(pos, "")
		d.Location.Span = wordSpan(d.Excerpt, d.Location.Col)
		return d
	}
	var el resolve.ErrorList
	if errors.As(err, &el) {
		for _, re := range el {
			l = append(l, at(re.Pos, re.Msg))
		}
		return l
	}
	var se syntax.Error
	if errors.As(err, &se) {
		return diag.List{at(se.Pos, se.Msg)}
	}
	return diag.Wrap("eval", err)
}

// preloadAll runs the modules f loads, like preload, and returns them by
// module name (nil for those that failed) with the first error.
func (e *Evaluator) preloadAll(f *syntax.File, from string) (map[string]starlark.StringDict, error) {
	mods := map[string]starlark.StringDict{}
	var first error
	for _, st := range f.Stmts {
		ld, ok := st.(*syntax.LoadStmt)
		if !ok {
			continue
		}
		name := ld.ModuleName()
		if _, done := mods[name]; done {
			continue
		}
		key, err := e.resolve(name, from)
		var g starlark.StringDict
		if err == nil {
			g, err = e.loadKey(key, from)
		}
		mods[name] = g
		if err != nil && first == nil {
			first = fmt.Errorf("load(%q): %w", name, err)
		}
	}
	return mods, first
}

// untypedModule is the static view of a module that failed to load in
// inference mode: it exports anything, untyped.
type untypedModule struct{}

func (untypedModule) HasExport(string) bool                      { return true }
func (untypedModule) Exports() []string                          { return nil }
func (untypedModule) ExportType(string) types.Type               { return nil }
func (untypedModule) ExportConstructor(string) types.Constructor { return nil }

// inferMode marks every def of f as typed, without changing its type:
// an unannotated def gets the result type Any (its result type anyway),
// so the checker infers the types of its variables. Unannotated ctx
// parameters get Ctx, and the conventional parameters of validate and
// test_* functions their types.
func inferMode(f *syntax.File, s *Scope, file string) {
	schemaFile := s != nil && file == s.SchemaFile()
	testFile := s != nil && IsTestFile(file)
	syntax.Walk(f, func(n syntax.Node) bool {
		d, ok := n.(*syntax.DefStmt)
		if !ok {
			return true
		}
		for i, p := range d.Params {
			id, ok := p.(*syntax.Ident)
			if !ok {
				if b, ok := p.(*syntax.BinaryExpr); ok {
					id, _ = b.X.(*syntax.Ident)
				}
			}
			if id == nil || d.ParamType(i) != nil {
				continue
			}
			typ := ""
			switch {
			case id.Name == "ctx":
				typ = "Ctx"
			case i == 0 && schemaFile && d.Name.Name == "validate":
				typ = "Values"
			case i == 0 && testFile && strings.HasPrefix(d.Name.Name, "test_"):
				typ = "T"
			}
			if typ == "" {
				continue
			}
			if d.ParamTypes == nil {
				d.ParamTypes = make([]syntax.Expr, len(d.Params))
			}
			d.ParamTypes[i] = &syntax.Ident{NamePos: id.NamePos, Name: typ}
		}
		if !d.HasTypeAnnotations() {
			d.ResultType = &syntax.Ident{NamePos: d.Name.NamePos, Name: "Any"}
		}
		return true
	})
}

// clearResolution undoes resolve.File, so that f can be resolved again.
func clearResolution(f *syntax.File) {
	f.Module = nil
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Ident:
			n.Binding = nil
		case *syntax.DefStmt:
			n.Function = nil
		case *syntax.LambdaExpr:
			n.Function = nil
		case *syntax.Comprehension:
			// No resolver state.
		}
		return true
	})
}

// StdSource returns the source of an @std module, for Analyze.
func StdSource(name string) ([]byte, bool) {
	src, ok := stdlib.Source(name)
	return []byte(src), ok
}

// PredeclaredType returns the static type of a name predeclared in the
// files of scope s (nil: @std files): a universe name, a Starlark
// built-in, or a type name (Ctx, Values, ...). It returns nil for other
// names.
func (e *Evaluator) PredeclaredType(s *Scope, file, name string) types.Type {
	predecl := e.stdDecl
	if s != nil {
		predecl = e.predeclFor(s, file)
	}
	if v, ok := predecl[name]; ok {
		return starlark.StarlarkType(v)
	}
	if t := starlark.UniversalType(name); t != nil {
		return t
	}
	return nil
}

// PredeclaredNames lists the names predeclared in the files of scope s
// (see PredeclaredType), without the Starlark built-ins.
func (e *Evaluator) PredeclaredNames(s *Scope, file string) []string {
	predecl := e.stdDecl
	if s != nil {
		predecl = e.predeclFor(s, file)
	}
	var out []string
	for k := range predecl {
		if !strings.HasPrefix(k, "_") {
			out = append(out, k)
		}
	}
	return out
}

// Exports loads the module a load() label names, as file of scope s
// (nil: an @std file) would, and returns its globals.
func (e *Evaluator) Exports(s *Scope, file, label string) (starlark.StringDict, error) {
	from := "@std//" + file
	if s != nil {
		from = s.Filename(file)
	}
	key, err := e.resolve(label, from)
	if err != nil {
		return nil, err
	}
	return e.loadKey(key, from)
}
