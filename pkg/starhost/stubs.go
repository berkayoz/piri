package starhost

import (
	"fmt"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"go.starlark.net/types"
	"go.starlark.net/types/stubgen"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/stdlib"
)

// An owner is the interface file that declares a type, and its name
// there.
type owner struct {
	repo string // the label repository of the file: "@k8s", "@piri", ...
	file string // the file, relative to the repository's directory
	name string
}

// A generator generates the interface files that describe the types of
// a package tree, from the types its evaluator checks with.
type generator struct {
	ev *eval.Evaluator

	// owner maps each record, dict shape and alias type written to the
	// file that declares it.
	owner map[types.Type]owner
	// shared maps the names of the files of the shared directory,
	// relative to it, to their contents.
	shared map[string][]byte
	// local maps the names of the files of the package's directory,
	// relative to it, to their contents.
	local map[string][]byte
	// modules are the interface files, by repository and name within
	// it, for tests.
	modules map[[2]string]*stubgen.Module
}

// Label repositories.
const (
	repoK8s   = "@k8s"  // shared: k8s/
	repoStd   = "@std"  // shared: std/
	repoPiri  = "@piri" // shared: piri/, the types piri gives every package
	repoCRD   = "@crd"  // the package directory's crd/
	repoLocal = "//"    // the package directory (names relative to it)
)

// sharedRepos are the repositories of the shared directory, by their
// directory in it.
var sharedRepos = map[string]string{repoK8s: "k8s", repoStd: "std", repoPiri: "piri"}

// stdEnvFile is the environment of @std files, relative to @piri. It
// declares the names that piri predeclares in every file (as the
// environment of library files does), so it is also the environment of
// the files of a package that piri can't describe.
const stdEnvFile = "env/std.stari"

func newGenerator(ev *eval.Evaluator) *generator {
	return &generator{
		ev:      ev,
		owner:   map[types.Type]owner{},
		shared:  map[string][]byte{},
		local:   map[string][]byte{},
		modules: map[[2]string]*stubgen.Module{},
	}
}

// run generates the interface files of the evaluator's tree, or, if it
// has none, only the shared ones.
func (g *generator) run() error {
	g.own(quantity.Type, repoPiri, "quantity.stari", "Quantity")
	if err := g.k8s(); err != nil {
		return err
	}
	if err := g.std(); err != nil {
		return err
	}
	if err := g.piriTypes(); err != nil {
		return err
	}
	// Before any type is declared outside the shared directory.
	if err := g.env(nil, ""); err != nil {
		return err
	}
	if g.ev.Root() != nil {
		if err := g.crds(); err != nil {
			return err
		}
		scopes := scopesOf(g.ev)
		// Dependencies first, so that their files declare their types.
		for i := len(scopes) - 1; i >= 0; i-- {
			if err := g.scope(scopes[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// scopesOf returns the package scopes of an evaluator's tree: the root,
// then its dependencies, depth first in manifest order.
func scopesOf(ev *eval.Evaluator) []*eval.Scope {
	var out []*eval.Scope
	var walk func(s *eval.Scope)
	walk = func(s *eval.Scope) {
		out = append(out, s)
		for _, a := range s.Node.Aliases {
			if d := s.Dep(a); d != nil {
				walk(d)
			}
		}
	}
	if r := ev.Root(); r != nil {
		walk(r)
	}
	return out
}

// scopeID names a scope's files: "root", or its alias path.
func scopeID(s *eval.Scope) string {
	if s.Node.Path == "" {
		return "root"
	}
	return strings.ReplaceAll(s.Node.Path, "/", "-")
}

// write writes an interface file of a repository (rel is relative to
// the repository's directory).
func (g *generator) write(repo, rel string, m *stubgen.Module) error {
	m.Resolve = g.resolver(repo, rel)
	data, err := stubgen.Write(m)
	if err != nil {
		return fmt.Errorf("%s: %v", strings.TrimPrefix(repo+"//"+rel, "////"), err)
	}
	g.put(repo, rel, data)
	g.modules[[2]string{repo, rel}] = m
	return nil
}

// put adds a file of a repository (rel is relative to the repository's
// directory).
func (g *generator) put(repo, rel string, data []byte) {
	switch repo {
	case repoK8s, repoStd, repoPiri:
		g.shared[sharedRepos[repo]+"/"+rel] = data
	case repoCRD:
		g.local["crd/"+rel] = data
	default:
		g.local[rel] = data
	}
}

// resolver returns the stubgen resolver of the file rel of repo: the
// label of the file that declares a type, relative to repo when it is
// the same repository.
func (g *generator) resolver(repo, rel string) stubgen.Resolver {
	return func(t types.Type) (string, string, bool) {
		o, ok := g.owner[t]
		if !ok || o.repo == repo && o.file == rel {
			return "", "", false
		}
		if o.repo == repoLocal {
			// The package directory is a package of its own.
			return "//" + o.file, o.name, true
		}
		if o.repo == repo && sharedRepos[repo] != "" {
			// Within a package, "//" is its root.
			return "//" + o.file, o.name, true
		}
		return o.repo + "//" + o.file, o.name, true
	}
}

// own records that the file declares t as name.
func (g *generator) own(t types.Type, repo, file, name string) {
	if _, ok := g.owner[t]; !ok {
		g.owner[t] = owner{repo, file, name}
	}
}

// k8s writes the interface files of the @k8s modules.
func (g *generator) k8s() error {
	conv := g.ev.Converter()
	b := conv.Bundle
	for _, m := range b.Modules() {
		for name, def := range b.Module(m) {
			r := conv.Record(def)
			g.own(r, repoK8s, m+".stari", name)
			if s := r.DictShape(); s != nil {
				g.own(s, repoK8s, m+".stari", s.Name())
			}
		}
	}
	for _, m := range b.Modules() {
		defs := b.Module(m)
		mod := &stubgen.Module{Doc: fmt.Sprintf("The Kubernetes %s types of @k8s//%s.", b.KubeVersion, m)}
		for _, name := range sortedKeys(defs) {
			r := conv.Record(defs[name])
			mod.Entries = append(mod.Entries, stubgen.TypeEntry(name, r))
			if s := r.DictShape(); s != nil {
				mod.Entries = append(mod.Entries, stubgen.TypeEntry(s.Name(), s))
			}
		}
		if err := g.write(repoK8s, m+".stari", mod); err != nil {
			return err
		}
	}
	return nil
}

// std writes @std: the sources of its Starlark modules, and interface
// files for its native modules (schema and lifecycle).
func (g *generator) std() error {
	for _, n := range stdlib.Names() {
		src, _ := stdlib.Source(n)
		g.put(repoStd, n+".star", src)
	}
	dsl := schema.DSLTypesOf(g.ev.Converter().Bundle)
	g.own(schema.SchemaType, repoStd, "schema.stari", "Schema")
	g.own(schema.ErrorType, repoStd, "schema.stari", "ValidationError")
	g.own(dsl.Module, repoStd, "schema.stari", "SchemaModule")
	g.own(dsl.GroupVersions, repoStd, "schema.stari", "K8sGroupVersion")
	g.own(dsl.TypeNames, repoStd, "schema.stari", "K8sTypeName")
	g.own(eval.PhaseType, repoStd, "lifecycle.stari", "Phase")
	err := g.write(repoStd, "schema.stari", &stubgen.Module{Doc: "The values schema DSL (docs/05).", Entries: []stubgen.Entry{
		stubgen.TypeEntry("Schema", schema.SchemaType),
		stubgen.TypeEntry("ValidationError", schema.ErrorType),
		stubgen.TypeEntry("K8sGroupVersion", dsl.GroupVersions),
		stubgen.TypeEntry("K8sTypeName", dsl.TypeNames),
		stubgen.TypeEntry("SchemaModule", dsl.Module),
		stubgen.ValueEntry("s", dsl.Module),
	}})
	if err != nil {
		return err
	}
	err = g.write(repoStd, "lifecycle.stari", &stubgen.Module{Doc: "Lifecycle phases (docs/04).", Entries: []stubgen.Entry{
		stubgen.TypeEntry("Phase", eval.PhaseType),
		stubgen.ValueEntry("phase", g.exportType("@std//lifecycle", "phase")),
	}})
	if err != nil {
		return err
	}
	// @std//objects calls a native module that files can't declare, so
	// tools use its interface (which wins over its source).
	return g.stdInterface("objects")
}

// stdInterface writes the interface file of the @std module name, from
// the types of its exports.
func (g *generator) stdInterface(name string) error {
	globals, err := g.ev.Exports(nil, "x.star", "@std//"+name)
	if err != nil {
		return err
	}
	m := &stubgen.Module{}
	if src, ok := stdlib.Source(name); ok {
		if f, err := eval.FileOptions.Parse(name+".star", src, 0); err == nil {
			m.Doc = docstring(f)
		}
	}
	for _, k := range sortedKeys(globals) {
		if strings.HasPrefix(k, "_") {
			continue
		}
		t := starlark.StarlarkType(globals[k])
		if fn, ok := globals[k].(*starlark.Function); ok {
			if c, ok := t.(types.CallableType); ok && fn.Doc() != "" {
				t = types.Document(c, types.CallableDoc{Name: k, Doc: fn.Doc(), ParamDocs: types.DocstringParams(fn.Doc())})
			}
		}
		m.Entries = append(m.Entries, stubgen.ValueEntry(k, t))
	}
	return g.write(repoStd, name+".stari", m)
}

// docstring returns the docstring of a file, if any.
func docstring(f *syntax.File) string {
	if len(f.Stmts) == 0 {
		return ""
	}
	if e, ok := f.Stmts[0].(*syntax.ExprStmt); ok {
		if lit, ok := e.X.(*syntax.Literal); ok && lit.Token == syntax.STRING {
			s, _ := lit.Value.(string)
			return s
		}
	}
	return ""
}

// exportType returns the static type of a name a module exports.
func (g *generator) exportType(label, name string) types.Type {
	globals, err := g.ev.Exports(nil, "x.star", label)
	if err != nil {
		panic(fmt.Sprintf("starhost: %s: %v", label, err))
	}
	return starlark.StarlarkType(globals[name])
}

// crds writes the @crd modules of every scope, in one directory: a CRD
// kind has one record (pkg/k8s/typed), whichever package sees it.
func (g *generator) crds() error {
	conv := g.ev.Converter()
	mods := map[string]map[string]starlark.Value{}
	for _, s := range scopesOf(g.ev) {
		for _, gv := range s.Types.Modules() {
			ctors := conv.Constructors(s.Types.Module(gv))
			if mods[gv] == nil {
				mods[gv] = map[string]starlark.Value{}
			}
			for name, v := range ctors {
				if _, ok := mods[gv][name]; !ok {
					mods[gv][name] = v
				}
			}
		}
	}
	entries := map[string][]stubgen.Entry{}
	for _, gv := range sortedKeys(mods) {
		file := gv + ".stari"
		for _, name := range sortedKeys(mods[gv]) {
			tc, ok := mods[gv][name].(starlark.TypeConstructorValue)
			if !ok {
				continue
			}
			t, err := tc.TypeConstructor().Apply(nil)
			if err != nil {
				continue
			}
			if _, ok := t.(*types.Record); !ok {
				if _, ok := t.(*types.DictShape); !ok {
					continue
				}
			}
			g.own(t, repoCRD, file, name)
			entries[gv] = append(entries[gv], stubgen.TypeEntry(name, t))
		}
	}
	for _, gv := range sortedKeys(entries) {
		err := g.write(repoCRD, gv+".stari", &stubgen.Module{
			Doc:     "The types of the CRDs of " + gv + " (@crd//" + gv + ").",
			Entries: entries[gv],
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// piriTypes writes piri.stari: the types shared by every package.
func (g *generator) piriTypes() error {
	const file = "piri.stari"
	shared := []struct {
		name string
		t    types.Type
	}{
		{"Ctx", eval.GenericCtx},
		{"Release", eval.ReleaseType},
		{"PackageInfo", eval.PackageInfoType},
		{"Kube", eval.KubeType},
		{"KubeVersion", eval.KubeVersionType},
		{"Files", eval.FilesType},
		{"RenderResult", eval.RenderResultType},
		{"PhaseInfo", eval.PhaseInfoType},
		{"PolicyViolation", eval.PolicyViolationType},
		{"T", eval.TestType},
		{"Dependency", eval.DependencyType},
		{"Library", eval.LibraryDependencyType},
		{"Version", eval.VersionType},
		{"QuantityModule", quantity.ModuleType},
	}
	for _, n := range sortedKeys(eval.ModuleTypes) {
		r := eval.ModuleTypes[n]
		shared = append(shared, struct {
			name string
			t    types.Type
		}{r.Name(), r})
	}
	err := g.write(repoPiri, "quantity.stari", &stubgen.Module{
		Doc:     "Kubernetes resource quantities.",
		Entries: []stubgen.Entry{stubgen.TypeEntry("Quantity", quantity.Type)},
	})
	if err != nil {
		return err
	}
	m := &stubgen.Module{Doc: "The types piri gives every package's Starlark code."}
	for _, s := range shared {
		g.own(s.t, repoPiri, file, s.name)
		m.Entries = append(m.Entries, stubgen.TypeEntry(s.name, s.t))
	}
	return g.write(repoPiri, file, m)
}

// scope writes the interface files of a package scope: pkg.stari, the
// types of its values, ctx, deps and t, and the environments of its
// files.
func (g *generator) scope(s *eval.Scope) error {
	id := scopeID(s)
	pkgFile := "pkg/" + id + ".stari"
	st := g.ev.TypesOf(s)
	var entries []stubgen.Entry
	declare := func(name string, t types.Type) {
		if _, ok := g.owner[t]; ok {
			return
		}
		g.own(t, repoLocal, pkgFile, name)
		entries = append(entries, stubgen.TypeEntry(name, t))
	}
	// Values records and shapes, reachable from Ctx, T and the
	// dependencies (whose render takes a ValuesDict).
	roots := []types.Type{st.Values, st.Ctx, st.Test, st.Deps}
	for _, a := range sortedKeys(st.Dependencies) {
		roots = append(roots, st.Dependencies[a])
	}
	reachable(roots, func(t types.Type) bool {
		switch t := t.(type) {
		case *types.Record:
			if _, ok := g.owner[t]; ok {
				return false // declared elsewhere; don't look inside
			}
			declare(t.Name(), t)
		case *types.DictShape:
			if _, ok := g.owner[t]; ok {
				return false
			}
			declare(t.Name(), t)
		}
		return true
	})
	err := g.write(repoLocal, pkgFile, &stubgen.Module{
		Doc:     "The types of " + s.Label + ": its values, ctx, deps and t.",
		Entries: entries,
	})
	if err != nil {
		return err
	}
	roles := []string{eval.RoleTest, eval.RoleSchema, eval.RolePackage}
	if s.Node.IsLibrary() {
		roles = []string{eval.RoleTest, eval.RoleLibrary}
	}
	for _, role := range roles {
		if err := g.env(s, role); err != nil {
			return err
		}
	}
	return nil
}

// envFile is the interface file of the environment of a role of scope s,
// relative to the package directory; or for nil (@std), relative to
// @piri.
func envFile(s *eval.Scope, role string) string {
	if s == nil {
		return stdEnvFile
	}
	return "env/" + scopeID(s) + "/" + role + ".stari"
}

// env writes the interface file that declares the predeclared names of
// the files of a role of scope s (nil: @std).
func (g *generator) env(s *eval.Scope, role string) error {
	repo := repoLocal
	if s == nil {
		repo = repoPiri
	}
	predecl := g.ev.PredeclaredFor(s, role)
	m := &stubgen.Module{Doc: "The names piri predeclares in these files."}
	for _, name := range sortedKeys(predecl) {
		if strings.HasPrefix(name, "_") {
			continue // not exported
		}
		e, ok := g.envEntry(name, predecl[name])
		if ok {
			m.Entries = append(m.Entries, e)
		}
	}
	return g.write(repo, envFile(s, role), m)
}

func (g *generator) envEntry(name string, v starlark.Value) (stubgen.Entry, bool) {
	if tv, ok := v.(*starlark.TypeValue); ok {
		t, err := tv.TypeConstructor().Apply(nil)
		if err != nil {
			return stubgen.Entry{}, false
		}
		return stubgen.TypeEntry(name, t), true
	}
	return stubgen.ValueEntry(name, starlark.StarlarkType(v)), true
}

// reachable calls visit for each type reachable from roots, once; it
// doesn't look within a type for which visit returns false.
func reachable(roots []types.Type, visit func(types.Type) bool) {
	seen := map[types.Type]bool{}
	var walk func(t types.Type)
	walk = func(t types.Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		if !visit(t) {
			return
		}
		switch t := t.(type) {
		case *types.Record:
			for _, f := range t.Fields() {
				walk(f.Type)
				walk(f.AssignType)
			}
			for _, s := range t.Supertypes(nil) {
				walk(s)
			}
			if c := t.ExplicitConstructor(); c != nil {
				walk(c)
			}
		case *types.DictShape:
			for _, k := range t.Keys() {
				walk(k.Type)
			}
		case *types.UnionType:
			for _, e := range t.Types() {
				walk(e)
			}
		case *types.DocumentedCallable:
			walk(t.Callable())
		case types.CallableType:
			for i := range t.NumNonResidualParams() {
				walk(t.ParamType(i))
			}
			walk(t.VarargsType())
			walk(t.KwargsType())
			walk(t.ResultType())
		case interface{ ElemType() types.Type }:
			walk(t.ElemType())
			if kv, ok := t.(interface{ KeyType() types.Type }); ok {
				walk(kv.KeyType())
			}
		}
		if f, ok := t.(*types.FixedTupleType); ok {
			for _, e := range f.ElemTypes() {
				walk(e)
			}
		}
		if m, ok := t.(interface{ ValueType() types.Type }); ok {
			walk(m.ValueType())
		}
	}
	for _, r := range roots {
		walk(r)
	}
}
