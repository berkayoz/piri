package eval

import (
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
	// File is the syntax tree whose expressions Type describes. It is the
	// tree passed to Analyze, resolved and checked in the inference mode
	// (see Analyze).
	File *syntax.File
	// Errors are the static errors of the file as piri reports them
	// before running it ("types" diagnostics, or a syntax or resolution
	// error), from a separate, unmodified parse of src. They are nil when
	// a load failed (running the file reports that), and in LoadErr.
	Errors diag.List
	// LoadErr is the first load that failed, if any.
	LoadErr error

	table  *types.Table
	module types.Module
}

// Type returns the static type of expression e of File, or nil if it is
// unknown (Any).
func (a *Analysis) Type(e syntax.Expr) (t types.Type) {
	if a == nil || a.table == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			t = nil // an expression the checker didn't resolve
		}
	}()
	t, _ = types.InferType(e, a.table, a.module)
	if t == types.Any {
		return nil
	}
	return t
}

// BindingType returns the type of the variable or parameter an
// identifier of File refers to (declared or inferred), or nil.
func (a *Analysis) BindingType(id *syntax.Ident) types.Type {
	if a == nil || a.table == nil {
		return nil
	}
	b, ok := id.Binding.(*resolve.Binding)
	if !ok || b == nil {
		return nil
	}
	if t := a.table.BindingType(b); t != nil && t != types.Any {
		return t
	}
	return nil
}

// Constructor returns the type constructor a name of File denotes in a
// type expression (a load, a type alias, or a predeclared type name), or
// nil.
func (a *Analysis) Constructor(id *syntax.Ident) types.Constructor {
	if a == nil || a.table == nil {
		return nil
	}
	b, ok := id.Binding.(*resolve.Binding)
	if !ok || b == nil {
		return nil
	}
	if c := a.table.Constructor(b); c != nil {
		return c
	}
	return a.module.TypeConstructor(b.Scope, id.Name)
}

// Analyze checks a file of scope s (s nil: an @std module, file its
// name) with source src, without running it. The modules it loads run
// (from disk), as they do before a file runs.
//
// f, the tree the types are reported for, is a parse of src or of a
// repaired copy of it (an editor's buffer during completion). Analyze
// resolves and checks f in an inference mode, which treats every def as
// typed, so that variables in unannotated code get the types of their
// first assignments; it gives unannotated parameters named ctx the type
// Ctx, the first parameter of validate in the schema file the type
// Values, and that of test_* functions in test files the type T. Errors
// of this mode are not reported: Errors has those of the file as is.
func (e *Evaluator) Analyze(s *Scope, file string, src []byte, f *syntax.File) (res *Analysis) {
	res = &Analysis{File: f}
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
	orig, err := FileOptions.Parse(name, src, 0)
	if err != nil {
		res.Errors = diag.Wrap("eval", err)
		return res
	}
	mods, loadErr := e.preloadAll(orig, name)
	res.LoadErr = loadErr
	if loadErr == nil {
		loader := func(m string) (types.LoadableModule, error) { return starlark.LoadableModule(mods[m]), nil }
		if err := e.check(orig, predecl, loader); err != nil {
			res.Errors = diag.Wrap("eval", err)
		}
	}

	// The tree the types are reported for, in inference mode.
	if f == nil {
		return res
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
	return res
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
