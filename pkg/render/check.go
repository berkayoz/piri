package render

import (
	"sort"
	"strings"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/resolve"
)

// Check reports the static errors (syntax, names, types) of every
// Starlark file of the package req.Package, without running them; the
// modules they load do run. It checks files that no render loads, such
// as the files of a library package, which a render checks only when it
// loads them.
func Check(req Request) diag.List {
	rs := req.Resolver
	if rs == nil {
		rs = &resolve.Resolver{}
	}
	tree, err := rs.Resolve(req.Context, req.Package)
	if err != nil {
		return diag.Wrap("package", err)
	}
	defer tree.Close()
	prof, err := resolveProfile(tree.Manifest(), req)
	if err != nil {
		return diag.Wrap("profile", err)
	}
	ev, err := eval.New(eval.Options{Root: tree, Profile: prof, MaxSteps: req.MaxSteps})
	if err != nil {
		return diag.Wrap("eval", err)
	}
	pkg := ev.Root().Package()
	files, err := pkg.Walk()
	if err != nil {
		return diag.Wrap("package", err)
	}
	sort.Strings(files)
	var out diag.List
	for _, file := range files {
		if !strings.HasSuffix(file, ".star") {
			continue
		}
		src, err := pkg.ReadFile(file)
		if err != nil {
			out = append(out, diag.Wrap("package", err)...)
			continue
		}
		out = append(out, ev.Analyze(ev.Root(), file, src, nil).Errors...)
	}
	return out
}
