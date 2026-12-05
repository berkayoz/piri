// Package starproject writes the files through which Starlark tools, such
// as the starlark-go fork's language server (starlark-lsp) and its check
// command, understand a piri package, without running piri:
//
//   - starlark-project.json, at the package root: its packages (the root
//     and its dependencies), how their load labels resolve, which
//     interface file declares the predeclared names of which files, the
//     dialect, and a rebuild command (piri project) to run again when the
//     files the others derive from change;
//   - interface files (.stari) declaring piri's types and predeclared
//     names, under .piri/types in the package, generated from the types
//     piri's evaluator checks with (go.starlark.net/types/stubgen);
//   - a shared directory, in the user cache directory, with the
//     interface files of @k8s, the sources of @std, and the types piri
//     gives every package (@piri), which is a project of its own (with a
//     starlark-project.json), so that its files are understood wherever
//     they are loaded from;
//   - JSON Schemas of the package's values (.piri/schema), for editors'
//     YAML support.
//
// None of this is a language server: piri describes itself in the
// formats the tools define.
package starproject

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"go.starlark.net/lsp/project"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"go.starlark.net/types"
	"go.starlark.net/types/stubgen"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/startype"
	"piri.dev/piri/pkg/stdlib"
)

// Dir is the directory of generated files within a package.
const Dir = ".piri"

// Options configure Write.
type Options struct {
	// Package is the package directory.
	Package string
	// Resolver resolves the package's dependencies (it may fetch them).
	Resolver *resolve.Resolver
	// CacheDir holds the files packages share ("" for the user cache
	// directory's piri/editor).
	CacheDir string
	// Command is the rebuild command, which writes the files again,
	// such as {"/usr/local/bin/piri", "project", "."}. Nil means none.
	Command []string
}

// Result lists what Write wrote.
type Result struct {
	// ProjectFile is the name of starlark-project.json.
	ProjectFile string
	// Files are the generated files, outside the cache.
	Files []string

	// modules are the interface files written, by repository and name
	// within it, for tests; sharedDir is the shared directory.
	modules   map[[2]string]*stubgen.Module
	sharedDir string
}

// Write writes the project file and the files it refers to.
func Write(ctx context.Context, opts Options) (*Result, error) {
	root, err := filepath.Abs(opts.Package)
	if err != nil {
		return nil, err
	}
	res := opts.Resolver
	if res == nil {
		res = &resolve.Resolver{}
	}
	tree, err := res.Resolve(ctx, root)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	if tree.Pkg.Dir == "" {
		return nil, fmt.Errorf("%s is not a package directory", opts.Package)
	}
	prof, err := render.ResolveProfile(tree.Manifest(), render.Request{})
	if err != nil {
		return nil, err
	}
	ev, err := eval.New(eval.Options{Root: tree, Profile: prof})
	if err != nil {
		return nil, err
	}
	cache := opts.CacheDir
	if cache == "" {
		d, err := os.UserCacheDir()
		if err != nil {
			d = os.TempDir()
		}
		cache = filepath.Join(d, "piri", "editor")
	}
	g := &generator{
		root:  root,
		out:   filepath.Join(root, Dir),
		cache: cache,
		ev:    ev,
		owner: map[types.Type]owner{},
		files: map[string][]byte{},
	}
	if err := g.run(opts.Command); err != nil {
		return nil, err
	}
	return g.flush()
}

// An owner is the interface file that declares a type, and its name
// there.
type owner struct {
	repo string // the label repository of the file: "@k8s", "@piri", ...
	file string // the file, relative to the repository's directory
	name string
}

type generator struct {
	root, out, cache string
	ev               *eval.Evaluator

	// sharedDir is the shared directory, named by a hash of its files.
	sharedDir string
	// owner maps each record, dict shape and alias type written to the
	// file that declares it.
	owner map[types.Type]owner
	// files maps the names of the files to write to their contents.
	files map[string][]byte
	// shared maps the names of the files of the shared directory,
	// relative to it, to their contents; they are written once.
	shared map[string][]byte
	// cached are other files of the cache, written only if missing.
	cached map[string][]byte
	// modules are the interface files, by repository and name within
	// it, for tests.
	modules map[[2]string]*stubgen.Module

	project project.File
}

// Label repositories.
const (
	repoK8s   = "@k8s"  // shared: k8s/
	repoStd   = "@std"  // shared: std/
	repoPiri  = "@piri" // shared: piri/, the types piri gives every package
	repoCRD   = "@crd"  // the package's .piri/types/crd
	repoLocal = "//"    // the package's .piri/types (names relative to the root)
)

// sharedRepos are the repositories of the shared directory, by their
// directory in it.
var sharedRepos = map[string]string{repoK8s: "k8s", repoStd: "std", repoPiri: "piri"}

// typesDir is the directory of the package's generated interface files.
func (g *generator) typesDir() string { return filepath.Join(g.out, "types") }

func (g *generator) run(command []string) error {
	g.cached = map[string][]byte{}
	g.shared = map[string][]byte{}
	// Quantity is not a record; files refer to its stand-in.
	g.own(quantity.Type, repoPiri, "quantity.stari", "Quantity")
	g.own(quantityStandIn, repoPiri, "quantity.stari", "Quantity")
	if err := g.k8s(); err != nil {
		return err
	}
	if err := g.std(); err != nil {
		return err
	}
	if err := g.crds(); err != nil {
		return err
	}
	if err := g.piriTypes(); err != nil {
		return err
	}
	scopes := g.scopes()
	// Dependencies first, so that their files declare their types.
	for i := len(scopes) - 1; i >= 0; i-- {
		if err := g.scope(scopes[i]); err != nil {
			return err
		}
	}
	if err := g.env(nil, ""); err != nil {
		return err
	}
	if err := g.schemas(); err != nil {
		return err
	}
	g.finishShared()
	g.projectFile(scopes, command)
	return nil
}

// finishShared names the shared directory by a hash of its files, and
// adds its project file.
func (g *generator) finishShared() {
	h := sha256.New()
	for _, name := range sortedKeys(g.shared) {
		fmt.Fprintf(h, "%s\n%d\n", name, len(g.shared[name]))
		h.Write(g.shared[name])
	}
	g.sharedDir = filepath.Join(g.cache, "shared", hex.EncodeToString(h.Sum(nil))[:16])
	labels := map[string]string{}
	for repo, dir := range sharedRepos {
		labels[repo] = dir
	}
	proj := project.File{Version: project.Version, Packages: []*project.Package{
		{Name: repoK8s, Root: "k8s", Labels: labels},
		{Name: repoPiri, Root: "piri", Labels: labels},
		{
			Name:        repoStd,
			Root:        "std",
			Labels:      labels,
			Predeclared: []project.Predeclared{{Files: "**/*.star", Interface: "piri/" + envFile(nil, "")}},
			Dialect:     dialect(),
		},
	}}
	data, _ := json.MarshalIndent(&proj, "", "  ")
	g.shared[project.FileName] = append(data, '\n')
	for name, data := range g.shared {
		g.cached[filepath.Join(g.sharedDir, filepath.FromSlash(name))] = data
	}
}

// scopes returns the package scopes of the tree: the root, then its
// dependencies, depth first in manifest order.
func (g *generator) scopes() []*eval.Scope {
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
	walk(g.ev.Root())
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
	if g.modules == nil {
		g.modules = map[[2]string]*stubgen.Module{}
	}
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
		g.files[filepath.Join(g.typesDir(), "crd", filepath.FromSlash(rel))] = data
	default:
		g.files[filepath.Join(g.root, filepath.FromSlash(rel))] = data
	}
}

// localFile returns the name, relative to the package root, of a
// generated file of the package (rel is relative to .piri/types).
func localFile(rel string) string { return Dir + "/types/" + rel }

// resolver returns the stubgen resolver of the file rel of repo: the
// label of the file that declares a type, relative to repo when it is
// the same repository.
func (g *generator) resolver(repo, rel string) stubgen.Resolver {
	return func(t types.Type) (string, string, bool) {
		o, ok := g.owner[t]
		if !ok || o.repo == repo && o.file == rel {
			return "", "", false
		}
		if o.repo == repoLocal || o.repo == repo && sharedRepos[repo] != "" {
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
		panic(fmt.Sprintf("starproject: %s: %v", label, err))
	}
	return starlark.StarlarkType(globals[name])
}

// crds writes the @crd modules of every scope, in one directory: a CRD
// kind has one record (pkg/k8s/typed), whichever package sees it.
func (g *generator) crds() error {
	conv := g.ev.Converter()
	mods := map[string]map[string]starlark.Value{}
	for _, s := range g.scopes() {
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

// quantityStandIn declares Quantity in interface files, which can't yet
// declare its operators (q + q, q < q).
var quantityStandIn = func() *types.Record {
	r := startype.NewRecord("Quantity", types.DocOf(quantity.Type)+"\n\n(Its operators are not declared here.)")
	for _, f := range []string{"value", "milli_value", "format"} {
		t := types.Field(quantity.Type, f, nil)
		doc := ""
		if d, ok := quantity.Type.(types.HasFieldDocs); ok {
			doc = d.FieldDoc(f)
		}
		startype.Field(r, f, t, doc)
	}
	return r
}()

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
		Entries: []stubgen.Entry{stubgen.TypeEntry("Quantity", quantityStandIn)},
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
	pkgFile := localFile("pkg/" + id + ".stari")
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
// relative to .piri/types; or for nil (@std), relative to @piri.
func envFile(s *eval.Scope, role string) string {
	if s == nil {
		return "env/std.stari"
	}
	return "env/" + scopeID(s) + "/" + role + ".stari"
}

// env writes the interface file that declares the predeclared names of
// the files of a role of scope s (nil: @std).
func (g *generator) env(s *eval.Scope, role string) error {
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
	if s == nil {
		return g.write(repoPiri, envFile(s, role), m)
	}
	return g.write(repoLocal, localFile(envFile(s, role)), m)
}

// structStandIn is the type of the struct function in interface files,
// which can't yet declare the struct type constructor.
var structStandIn = types.Document(startype.Sig("(**kwargs: Any) -> Any", nil), types.CallableDoc{
	Name: "struct",
	Doc:  "An immutable record (from `starlarkstruct`). Fields are read with `x.field`.",
})

func (g *generator) envEntry(name string, v starlark.Value) (stubgen.Entry, bool) {
	if name == "struct" {
		return stubgen.ValueEntry(name, structStandIn), true
	}
	if tv, ok := v.(*starlark.TypeValue); ok {
		t, err := tv.TypeConstructor().Apply(nil)
		if err != nil {
			return stubgen.Entry{}, false
		}
		if t == quantity.Type {
			t = quantityStandIn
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

// schemas writes the JSON Schemas of the root package's values: the
// full schema (values files and test cases), the partial one (layers),
// and that of Release files of the package.
func (g *generator) schemas() error {
	root := g.ev.Root()
	if root.Node.IsLibrary() {
		return nil
	}
	sch, _, err := g.ev.Schema(root)
	if err != nil || sch == nil {
		return nil // reported by piri lint
	}
	full, err := schema.ExportJSON(sch)
	if err != nil {
		return nil
	}
	partial, err := schema.PartialJSON(full)
	if err != nil {
		return err
	}
	dir := filepath.Join(g.out, "schema")
	g.files[filepath.Join(dir, "values.schema.json")] = full
	g.files[filepath.Join(dir, "values.partial.schema.json")] = partial
	g.files[filepath.Join(dir, "release.schema.json")] = schema.ReleaseJSON("values.schema.json", "values.partial.schema.json")
	return nil
}

// libFile is the file that the label @alias loads (see eval's load).
const libFile = "lib.star"

// dialect is piri's dialect (eval.FileOptions).
func dialect() *project.Dialect {
	t := true
	opts := *eval.FileOptions
	return &project.Dialect{
		Set:               &opts.Set,
		While:             &opts.While,
		TopLevelControl:   &opts.TopLevelControl,
		GlobalReassign:    &opts.GlobalReassign,
		Recursion:         &opts.Recursion,
		TypeSyntax:        &t,
		StaticTypeCheck:   &opts.StaticTypeCheck,
		DynamicTypeCheck:  &opts.DynamicTypeCheck,
		CheckUntypedCalls: &opts.CheckUntypedCalls,
	}
}

// projectFile builds starlark-project.json.
func (g *generator) projectFile(scopes []*eval.Scope, command []string) {
	g.project = project.File{Version: project.Version}
	shared := map[string]string{repoCRD: g.rel(filepath.Join(g.typesDir(), "crd"))}
	for repo, dir := range sharedRepos {
		shared[repo] = filepath.ToSlash(filepath.Join(g.sharedDir, dir))
	}
	for _, s := range scopes {
		dir := g.scopeDir(s)
		labels := maps.Clone(shared)
		for _, a := range s.Node.Aliases {
			if d := s.Dep(a); d != nil {
				labels["@"+a] = g.rel(g.scopeDir(d))
			}
		}
		name := "//"
		if s.Node.Path != "" {
			name = "@" + s.Node.Path
		}
		env := func(role string) string { return g.rel(filepath.Join(g.root, localFile(envFile(s, role)))) }
		envs := []project.Predeclared{{Files: "tests/*_test.star", Interface: env(eval.RoleTest)}}
		if s.Node.IsLibrary() {
			envs = append(envs, project.Predeclared{Files: "**/*.star", Interface: env(eval.RoleLibrary)})
		} else {
			if f := s.SchemaFile(); strings.HasSuffix(f, ".star") {
				envs = append(envs, project.Predeclared{Files: f, Interface: env(eval.RoleSchema)})
			}
			envs = append(envs, project.Predeclared{Files: "**/*.star", Interface: env(eval.RolePackage)})
		}
		g.project.Packages = append(g.project.Packages, &project.Package{
			Name:        name,
			Root:        g.rel(dir),
			Labels:      labels,
			RepoDefault: libFile,
			Predeclared: envs,
			Dialect:     dialect(),
		})
	}
	if len(command) > 0 {
		g.project.Rebuild = &project.Rebuild{
			Command: command,
			Watch:   g.watch(scopes),
		}
	}
}

// watch returns the globs of the files whose changes call for the files
// to be written again: the manifests, lockfiles, schemas and CRDs of the
// root and of its dependencies that are directories.
func (g *generator) watch(scopes []*eval.Scope) []string {
	var out []string
	for _, s := range scopes {
		dir := s.Package().Dir
		if dir == "" {
			continue // a registry package: it changes only with piri.lock
		}
		// Relative to the project file, perhaps with "../" segments.
		prefix, err := filepath.Rel(g.root, dir)
		if err != nil {
			prefix = dir
		}
		prefix = filepath.ToSlash(prefix)
		if prefix == "." {
			prefix = ""
		} else {
			prefix += "/"
		}
		m := s.Manifest()
		out = append(out, prefix+manifest.FileName, prefix+"piri.lock")
		if f := s.SchemaFile(); f != "" {
			out = append(out, prefix+f)
		}
		for _, p := range append(slices.Clone(m.Spec.CRDs.Install), m.Spec.CRDs.TypesOnly...) {
			out = append(out, prefix+p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// scopeDir returns the directory of a scope's files, extracting a
// registry package's into the cache.
func (g *generator) scopeDir(s *eval.Scope) string {
	if dir := s.Package().Dir; dir != "" {
		return dir
	}
	dir, err := g.extract(s.Package())
	if err != nil {
		return filepath.Join(g.cache, "packages", "unavailable")
	}
	return dir
}

// extract writes a registry package's files into the cache, keyed by
// digest, once.
func (g *generator) extract(pkg *pkgsrc.Package) (string, error) {
	if pkg.Digest == "" {
		return "", fmt.Errorf("package %s has neither a directory nor a digest", pkg.Source)
	}
	dir := filepath.Join(g.cache, "packages", strings.ReplaceAll(pkg.Digest, ":", "-"))
	if _, err := os.Stat(filepath.Join(dir, manifest.FileName)); err == nil {
		return dir, nil
	}
	err := fs.WalkDir(pkg.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		var buf bytes.Buffer
		if _, err := pkg.Copy(p, &buf); err != nil {
			return err
		}
		g.cached[filepath.Join(dir, filepath.FromSlash(p))] = buf.Bytes()
		return nil
	})
	return dir, err
}

// rel returns name relative to the package root if it is within it, and
// absolute otherwise.
func (g *generator) rel(name string) string {
	r, err := filepath.Rel(g.root, name)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(name)
	}
	return filepath.ToSlash(r)
}

// flush writes the files: the generated files of the package (replacing
// its .piri/types and .piri/schema), the shared ones that are missing,
// and the project file.
func (g *generator) flush() (*Result, error) {
	for name, data := range g.cached {
		if _, err := os.Stat(name); err == nil {
			continue
		}
		if err := writeAtomic(name, data, 0o444); err != nil {
			return nil, err
		}
	}
	for _, d := range []string{g.typesDir(), filepath.Join(g.out, "schema")} {
		if err := os.RemoveAll(d); err != nil {
			return nil, err
		}
	}
	res := &Result{modules: g.modules, sharedDir: g.sharedDir}
	for name, data := range g.files {
		if err := writeAtomic(name, data, 0o644); err != nil {
			return nil, err
		}
		res.Files = append(res.Files, name)
	}
	sort.Strings(res.Files)
	if err := writeAtomic(filepath.Join(g.out, ".gitignore"), []byte("# Written by piri project.\n*\n"), 0o644); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(&g.project, "", "  ")
	if err != nil {
		return nil, err
	}
	res.ProjectFile = filepath.Join(g.root, project.FileName)
	if err := writeAtomic(res.ProjectFile, append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	return res, nil
}

func writeAtomic(name string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	if old, err := os.ReadFile(name); err == nil && bytes.Equal(old, data) {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), name)
}

func sortedKeys[M ~map[string]V, V any](m M) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
