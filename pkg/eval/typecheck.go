package eval

import (
	"sort"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/diag"
)

// preload runs the modules that f loads, before f is compiled, and returns
// the loader that gives their static types to the checker. It reports
// false if a load failed; running f then reports the error.
func (e *Evaluator) preload(f *syntax.File, from string) (types.Loader, bool) {
	mods := map[string]starlark.StringDict{}
	ok := true
	for _, st := range f.Stmts {
		ld, isLoad := st.(*syntax.LoadStmt)
		if !isLoad {
			continue
		}
		name := ld.ModuleName()
		if _, done := mods[name]; done {
			continue
		}
		key, err := e.resolve(name, from)
		if err == nil {
			mods[name], err = e.loadKey(key, from)
		}
		if err != nil {
			ok = false
		}
	}
	if !ok {
		return nil, false
	}
	return func(module string) (types.LoadableModule, error) {
		return starlark.LoadableModule(mods[module]), nil
	}, true
}

// isUniversal reports the universal names of files with type syntax:
// the Starlark built-ins and the type names (Any, Sequence, ...).
func isUniversal(name string) bool {
	return starlark.Universe.Has(name) || types.Universe[name] != nil
}

// check resolves f and checks its types. Type errors are returned as a
// diag.List of "types" diagnostics; other errors (syntax, resolution) as
// they are.
func (e *Evaluator) check(f *syntax.File, predecl starlark.StringDict, loader types.Loader) error {
	if err := resolve.File(f, predecl.Has, isUniversal); err != nil {
		return err
	}
	module := starlark.TypeModule(predecl)
	table := types.Tag(f, module, loader)
	if err := table.Err(); err == nil {
		types.Check(f, table, module)
	}
	if errs := table.Errors(); len(errs) > 0 {
		return e.typeErrors(errs)
	}
	return nil
}

// typeErrors converts static type errors into diagnostics, in source
// order, once each: the checker reports an error in a parameter's
// annotation twice (for the function's type and for the parameter).
func (e *Evaluator) typeErrors(errs types.ErrorList) diag.List {
	sorted := append(types.ErrorList(nil), errs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i].Pos, sorted[j].Pos
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
	out := make(diag.List, 0, len(sorted))
	for i, te := range sorted {
		if i > 0 && sorted[i-1].Pos == te.Pos && sorted[i-1].Msg == te.Msg {
			continue
		}
		d := diag.New("types", te.Msg)
		d.Location, d.Excerpt = e.Locate(te.Pos, "")
		// "x.f does not have field" errors are at the dot: point at f.
		if c := d.Location.Col; c > 0 && c <= len(d.Excerpt) && d.Excerpt[c-1] == '.' {
			d.Location.Col++
		}
		d.Location.Span = wordSpan(d.Excerpt, d.Location.Col)
		out = append(out, d)
	}
	return out
}

// wordSpan is the length of the dotted name (x, x.f.g) at the 1-based
// column col of line, for underlining.
func wordSpan(line string, col int) int {
	i := col - 1
	if i < 0 || i >= len(line) {
		return 0
	}
	isWord := func(c byte) bool {
		return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	j := i
	for j < len(line) && (isWord(line[j]) || line[j] == '.' && j+1 < len(line) && isWord(line[j+1]) && j > i) {
		j++
	}
	return j - i
}
