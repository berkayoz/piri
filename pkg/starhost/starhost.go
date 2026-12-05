// Package starhost describes piri packages to Starlark tools, such as
// the starlark-go fork's language server (starlark-lsp) and its check
// command: it is piri's driver, in the terms of go.starlark.net/hostapi.
//
// For a package directory, [Describe] generates interface files (.stari)
// that declare piri's types and the names piri predeclares in each file,
// from the types piri's evaluator checks with
// (go.starlark.net/types/stubgen), writes them into piri's cache
// directory, and returns a description of the package's Starlark files:
// its packages (the package and its dependencies), how their load labels
// resolve, which interface file declares the predeclared names of which
// files, and the dialect. It writes nothing into the package.
//
// The editor/ directory of piri's cache directory holds:
//
//   - shared/<hash>: the interface files of @k8s, the sources of @std,
//     and the types piri gives every package (@piri), which the packages
//     that use the same version of piri and Kubernetes share;
//   - pkg/<hash>: the interface files of one package tree: the types of
//     its packages' values, ctx and dependencies, the environments of
//     their files, and @crd;
//   - packages/<digest>: the files of the registry packages of a tree.
//
// Each directory is named by a hash of its files (or the package's
// digest), and is written once, atomically: a directory exists whole or
// not at all. So queries for different packages, or for the same one,
// may run at once, a tool reading a directory never sees a partial one,
// and a directory that no description names any more is merely unused.
// Deleting editor/ is safe at any time: the next query writes what it
// needs.
//
// None of this is a language server: piri describes itself in the
// format the tools define.
package starhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.starlark.net/hostapi"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/cache"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/resolve"
)

// Name is piri's host name, and Marker the marker file of its projects.
const (
	Name   = "piri"
	Marker = manifest.FileName
)

// Manifest returns piri's host manifest, whose driver is the command
// args (such as {"/usr/local/bin/piri", "starlark-host"}).
func Manifest(args []string) *hostapi.Manifest {
	return &hostapi.Manifest{
		Version: hostapi.Version,
		Name:    Name,
		Markers: []string{Marker},
		Command: args,
	}
}

// Options configure Describe.
type Options struct {
	// CacheDir is piri's cache directory ("" for the default,
	// $XDG_CACHE_HOME/piri). Describe reads registry packages from it,
	// without contacting registries, and writes its files into its
	// editor/ directory.
	CacheDir string
}

// Handler returns the driver's handler, for hostapi.Serve and
// hostapi.Main.
func Handler(opts Options) func(context.Context, *hostapi.Request) (*hostapi.Response, error) {
	return func(ctx context.Context, req *hostapi.Request) (*hostapi.Response, error) {
		return Describe(ctx, req.Root, opts)
	}
}

// Describe describes the package in the directory root, writing the
// interface files the description names into the cache. It contacts no
// registry: a dependency that isn't in the cache is left out, with a
// diagnostic saying how to fetch it.
//
// Problems in the package's files are diagnostics of the response, and
// the description is as good as they allow: an invalid piri.yaml gives a
// description of the root with only the names piri predeclares in every
// file, and a values schema that fails gives its package's files ctx
// with values of type Any. Describe fails only if it can't write the
// cache.
func Describe(ctx context.Context, root string, opts Options) (*hostapi.Response, error) {
	d, err := describe(ctx, root, opts)
	if err != nil {
		return nil, err
	}
	return d.resp, nil
}

func describe(ctx context.Context, root string, opts Options) (*describer, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	pkgCache := opts.CacheDir
	if pkgCache == "" {
		if pkgCache, err = cache.DefaultDir(); err != nil {
			return nil, err
		}
	}
	d := &describer{
		root:     root,
		pkgCache: pkgCache,
		dir:      filepath.Join(pkgCache, "editor"),
		resp:     &hostapi.Response{Version: hostapi.Version, InterfaceVersion: hostapi.InterfaceVersion},
		extract:  map[string]*pkgsrc.Package{},
	}
	if err := d.describe(ctx); err != nil {
		return nil, err
	}
	return d, nil
}

// A describer describes one package.
type describer struct {
	root     string // the package directory
	pkgCache string // piri's cache directory
	dir      string // its editor/ directory

	resp *hostapi.Response
	// missing are the dependencies left out of the tree.
	missing []missingDep
	// extract are the registry packages of the tree to write into the
	// cache, by directory.
	extract map[string]*pkgsrc.Package

	sharedDir, pkgDir string
	// gen is the generator of the files written, for tests.
	gen *generator
}

type missingDep struct {
	parent *resolve.Node
	dep    manifest.Dependency
	err    error
}

func (d *describer) describe(ctx context.Context) error {
	res := &resolve.Resolver{
		CacheDir: d.pkgCache,
		Offline:  true,
		Unavailable: func(parent *resolve.Node, dep manifest.Dependency, err error) {
			d.missing = append(d.missing, missingDep{parent, dep, err})
		},
	}
	tree, err := res.Resolve(ctx, d.root)
	if err != nil {
		pkg, err1 := pkgsrc.Open(d.root)
		if err1 != nil {
			// piri.yaml is missing or invalid.
			d.errorf(manifest.FileName, err1)
			return d.minimal(nil)
		}
		defer pkg.Close()
		// The lockfile is missing or out of date, or a dependency is
		// invalid: describe the package without its dependencies.
		file := manifest.FileName
		if errors.Is(err, resolve.ErrLockOutOfDate) {
			file = lock.FileName
		}
		d.errorf(file, err)
		d.missing = nil
		tree = &resolve.Node{Pkg: pkg, Deps: map[string]*resolve.Node{}}
	} else {
		defer tree.Close()
	}
	prof, err := render.ResolveProfile(tree.Manifest(), render.Request{})
	if err != nil {
		d.errorf(manifest.FileName, err)
		return d.minimal(nil)
	}
	ev, err := eval.New(eval.Options{Root: tree, Profile: prof})
	if err != nil {
		// Invalid CRDs.
		d.errorf(manifest.FileName, err)
		return d.minimal(tree.Manifest())
	}
	scopes := scopesOf(ev)
	for _, s := range scopes {
		if s.Node.IsLibrary() {
			continue
		}
		if _, _, err := ev.Schema(s); err != nil {
			d.schemaError(scopes, s, err)
		}
	}
	g := newGenerator(ev)
	if err := g.run(); err != nil {
		d.errorf(manifest.FileName, fmt.Errorf("piri can't describe the package's types (please report this as a bug): %v", err))
		return d.minimal(tree.Manifest())
	}
	if err := d.write(g); err != nil {
		return err
	}
	d.packages(scopes)
	d.inputs(scopes)
	d.missingDeps()
	return d.flushPackages()
}

// minimal describes the root as a package whose files have only the
// names piri predeclares in every file, for a package piri can't
// describe; m is its manifest, if it could be read.
func (d *describer) minimal(m *manifest.Manifest) error {
	if m == nil {
		m = &manifest.Manifest{}
	}
	prof, err := render.ResolveProfile(m, render.Request{})
	if err != nil {
		return err
	}
	ev, err := eval.New(eval.Options{Profile: prof})
	if err != nil {
		return err
	}
	g := newGenerator(ev)
	if err := g.run(); err != nil {
		return err
	}
	if err := d.write(g); err != nil {
		return err
	}
	d.resp.Packages = append(d.sharedPackages(), &hostapi.Package{
		Name:        "//",
		Root:        ".",
		Labels:      d.sharedLabels(false),
		RepoDefault: libFile,
		Predeclared: []hostapi.Predeclared{{Files: "**/*.star", Interface: d.sharedFile(repoPiri, stdEnvFile)}},
		Dialect:     dialect(),
	})
	d.resp.Inputs = []string{manifest.FileName, lock.FileName}
	return nil
}

// write writes the generated files into the cache: the shared directory
// and the package directory, each named by a hash of its files.
func (d *describer) write(g *generator) error {
	d.gen = g
	h := hashFiles(g.shared, "")
	d.sharedDir = filepath.Join(d.dir, "shared", h)
	if err := writeDir(d.sharedDir, g.shared, sortedValues(sharedRepos)...); err != nil {
		return err
	}
	if len(g.local) == 0 {
		return nil
	}
	// The package's files are read with the shared ones they load.
	d.pkgDir = filepath.Join(d.dir, "pkg", hashFiles(g.local, h))
	return writeDir(d.pkgDir, g.local, "crd")
}

// hashFiles returns a hash of files, and of salt.
func hashFiles(files map[string][]byte, salt string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n", salt)
	for _, name := range sortedKeys(files) {
		fmt.Fprintf(h, "%s\n%d\n", name, len(files[name]))
		h.Write(files[name])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// sharedFile returns the absolute name of a file of a shared repository.
func (d *describer) sharedFile(repo, rel string) string {
	return filepath.ToSlash(filepath.Join(d.sharedDir, sharedRepos[repo], filepath.FromSlash(rel)))
}

// pkgFile returns the absolute name of a file of the package directory.
func (d *describer) pkgFile(rel string) string {
	return filepath.ToSlash(filepath.Join(d.pkgDir, filepath.FromSlash(rel)))
}

// sharedLabels returns the labels of the shared repositories (with
// @piri, only the generated files load it: piri's runtime doesn't have
// it).
func (d *describer) sharedLabels(piri bool) map[string]string {
	labels := map[string]string{}
	for repo := range sharedRepos {
		if repo != repoPiri || piri {
			labels[repo] = d.sharedFile(repo, "")
		}
	}
	return labels
}

// sharedPackages returns the packages of the shared directory. The
// sources of @std have the names piri predeclares in them.
func (d *describer) sharedPackages() []*hostapi.Package {
	labels := d.sharedLabels(true)
	return []*hostapi.Package{
		{Name: repoK8s, Root: labels[repoK8s], Labels: labels},
		{Name: repoPiri, Root: labels[repoPiri], Labels: labels},
		{
			Name:        repoStd,
			Root:        labels[repoStd],
			Labels:      labels,
			Predeclared: []hostapi.Predeclared{{Files: "**/*.star", Interface: d.sharedFile(repoPiri, stdEnvFile)}},
			Dialect:     dialect(),
		},
	}
}

// libFile is the file that the label @alias loads (see eval's load).
const libFile = "lib.star"

// dialect is piri's dialect (eval.FileOptions).
func dialect() *hostapi.Dialect { return hostapi.DialectOf(eval.FileOptions) }

// packages adds the packages of the tree to the response: the shared
// ones, the generated files of the tree, and a package for each package
// of the tree.
func (d *describer) packages(scopes []*eval.Scope) {
	d.resp.Packages = d.sharedPackages()
	shared := d.sharedLabels(true)
	shared[repoCRD] = d.pkgFile("crd")
	// The generated interface files are a package of their own: only
	// they load piri's common types, @piri, which piri's runtime
	// doesn't have, so package files don't see that label.
	d.resp.Packages = append(d.resp.Packages, &hostapi.Package{
		Name:    "@piri-types",
		Root:    d.pkgFile(""),
		Labels:  maps.Clone(shared),
		Dialect: dialect(),
	})
	delete(shared, repoPiri)
	for _, s := range scopes {
		labels := maps.Clone(shared)
		for _, a := range s.Node.Aliases {
			if dep := s.Dep(a); dep != nil {
				labels["@"+a] = d.rel(d.scopeDir(dep))
			}
		}
		name := "//"
		if s.Node.Path != "" {
			name = "@" + s.Node.Path
		}
		env := func(role string) string { return d.pkgFile(envFile(s, role)) }
		envs := []hostapi.Predeclared{{Files: "tests/*_test.star", Interface: env(eval.RoleTest)}}
		if s.Node.IsLibrary() {
			envs = append(envs, hostapi.Predeclared{Files: "**/*.star", Interface: env(eval.RoleLibrary)})
		} else {
			if f := s.SchemaFile(); strings.HasSuffix(f, ".star") {
				envs = append(envs, hostapi.Predeclared{Files: f, Interface: env(eval.RoleSchema)})
			}
			envs = append(envs, hostapi.Predeclared{Files: "**/*.star", Interface: env(eval.RolePackage)})
		}
		d.resp.Packages = append(d.resp.Packages, &hostapi.Package{
			Name:        name,
			Root:        d.rel(d.scopeDir(s)),
			Labels:      labels,
			RepoDefault: libFile,
			Predeclared: envs,
			Dialect:     dialect(),
		})
	}
}

// inputs sets the inputs of the response: the manifests, lockfiles,
// schemas and CRDs of the root and of its dependencies that are
// directories. (A registry package changes only with piri.lock.)
func (d *describer) inputs(scopes []*eval.Scope) {
	var out []string
	for _, s := range scopes {
		dir := s.Package().Dir
		if dir == "" {
			continue
		}
		prefix := d.inputPrefix(dir)
		m := s.Manifest()
		out = append(out, prefix+manifest.FileName, prefix+lock.FileName)
		if f := s.SchemaFile(); f != "" {
			out = append(out, prefix+f)
		}
		for _, p := range append(slices.Clone(m.Spec.CRDs.Install), m.Spec.CRDs.TypesOnly...) {
			out = append(out, prefix+p)
		}
	}
	d.resp.Inputs = append(d.resp.Inputs, out...)
}

// inputPrefix returns the prefix of the inputs of the files of dir:
// relative to the root, perhaps with "../" segments, or absolute.
func (d *describer) inputPrefix(dir string) string {
	prefix, err := filepath.Rel(d.root, dir)
	if err != nil {
		prefix = dir
	}
	prefix = filepath.ToSlash(prefix)
	if prefix == "." {
		return ""
	}
	return prefix + "/"
}

// missingDeps reports the dependencies left out of the tree, and adds
// the inputs whose changes may bring them.
func (d *describer) missingDeps() {
	blobs := false
	for _, m := range d.missing {
		var hint string
		if m.dep.Ref != "" {
			hint = "run `piri deps build` to fetch it (or `piri deps update`, to change the versions in piri.lock)"
			blobs = true
		} else if dir := m.parent.Pkg.Dir; dir != "" {
			d.resp.Inputs = append(d.resp.Inputs, d.inputPrefix(filepath.Join(dir, filepath.FromSlash(m.dep.Path)))+manifest.FileName)
		}
		msg := fmt.Sprintf("dependency %s is not available: %v", m.dep.Name, m.err)
		if hint != "" {
			msg += "; " + hint
		}
		hd := hostapi.Diagnostic{Message: msg}
		if dir := m.parent.Pkg.Dir; dir != "" {
			hd.File = d.rel(filepath.Join(dir, manifest.FileName))
			hd.Line, hd.Col = depPosition(filepath.Join(dir, manifest.FileName), m.dep.Name)
		}
		d.resp.Diagnostics = append(d.resp.Diagnostics, hd)
	}
	if blobs {
		// piri deps build adds blobs to the cache.
		d.resp.Inputs = append(d.resp.Inputs, filepath.ToSlash(filepath.Join(d.pkgCache, "blobs", "sha256", "*")))
	}
	slices.Sort(d.resp.Inputs)
	d.resp.Inputs = slices.Compact(d.resp.Inputs)
}

// depPosition returns the position of the name of the dependency in a
// piri.yaml file, or 0, 0.
func depPosition(file, name string) (int, int) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, 0
	}
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) == 0 {
		return 0, 0
	}
	deps := mapValue(mapValue(doc.Content[0], "spec"), "dependencies")
	if deps == nil {
		return 0, 0
	}
	for _, dep := range deps.Content {
		if n := mapValue(dep, "name"); n != nil && n.Value == name {
			return n.Line, n.Column
		}
	}
	return 0, 0
}

// mapValue returns the value of key in a YAML mapping, or nil.
func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// schemaError reports the error of the values schema of scope s.
func (d *describer) schemaError(scopes []*eval.Scope, s *eval.Scope, err error) {
	for _, x := range diag.Wrap("schema", err) {
		hd := hostapi.Diagnostic{Message: x.Message}
		if x.Severity == diag.Warning {
			hd.Severity = "warning"
		}
		if x.Hint != "" {
			hd.Message += " (" + x.Hint + ")"
		}
		// The file, if it is in a package directory.
		loc := x.Location
		in := s
		if loc.Package != "" {
			in = nil
			for _, t := range scopes {
				if t.Label == loc.Package {
					in = t
				}
			}
		}
		switch {
		case in != nil && in.Package().Dir != "" && loc.File != "" && !strings.Contains(loc.File, "//"):
			hd.File = d.rel(filepath.Join(in.Package().Dir, filepath.FromSlash(loc.File)))
			hd.Line, hd.Col = loc.Line, loc.Col
		case s.Package().Dir != "":
			hd.File = d.rel(filepath.Join(s.Package().Dir, filepath.FromSlash(s.SchemaFile())))
			if !loc.IsZero() {
				hd.Message = loc.String() + ": " + hd.Message
			}
		default:
			hd.Message = fmt.Sprintf("the values schema of dependency %s: %s", s.Label, x.Format())
		}
		d.resp.Diagnostics = append(d.resp.Diagnostics, hd)
	}
}

// yamlLine finds the line of a YAML error message.
var yamlLine = regexp.MustCompile(`\byaml: line (\d+):`)

// errorf reports an error on a file (relative to the root).
func (d *describer) errorf(file string, err error) {
	hd := hostapi.Diagnostic{File: file, Message: err.Error()}
	if file == manifest.FileName {
		hd.File = "" // the marker
	}
	if m := yamlLine.FindStringSubmatch(hd.Message); m != nil {
		hd.Line, _ = strconv.Atoi(m[1])
	}
	d.resp.Diagnostics = append(d.resp.Diagnostics, hd)
}

// scopeDir returns the directory of a scope's files, extracting a
// registry package's into the cache.
func (d *describer) scopeDir(s *eval.Scope) string {
	pkg := s.Package()
	if pkg.Dir != "" {
		return pkg.Dir
	}
	dir := filepath.Join(d.dir, "packages", strings.ReplaceAll(pkg.Digest, ":", "-"))
	if pkg.Digest == "" {
		dir = filepath.Join(d.dir, "packages", "unavailable")
	} else {
		d.extract[dir] = pkg
	}
	return dir
}

// flushPackages writes the files of the registry packages of the tree
// into the cache.
func (d *describer) flushPackages() error {
	for _, dir := range sortedKeys(d.extract) {
		if _, err := os.Stat(dir); err == nil {
			continue
		}
		pkg := d.extract[dir]
		files := map[string][]byte{}
		err := fs.WalkDir(pkg.FS(), ".", func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			var buf bytes.Buffer
			if _, err := pkg.Copy(p, &buf); err != nil {
				return err
			}
			files[p] = buf.Bytes()
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %v", pkg.Source, err)
		}
		if err := writeDir(dir, files); err != nil {
			return err
		}
	}
	return nil
}

// rel returns name relative to the root if it is within it, and
// absolute otherwise.
func (d *describer) rel(name string) string {
	r, err := filepath.Rel(d.root, name)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(name)
	}
	return filepath.ToSlash(r)
}

// writeDir writes the files (with slash-separated names relative to dir)
// and the directories subdirs, which may be empty, into the directory
// dir, unless it exists: into a temporary directory
// beside it, which it then renames. So dir exists whole or not at all,
// and when several processes write it at once, the first rename wins;
// the files are the same.
func writeDir(dir string, files map[string][]byte, subdirs ...string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".tmp-"+filepath.Base(dir)+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) // after a successful rename, there is nothing
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	for _, sub := range subdirs {
		if err := os.MkdirAll(filepath.Join(tmp, filepath.FromSlash(sub)), 0o755); err != nil {
			return err
		}
	}
	for _, name := range sortedKeys(files) {
		file := filepath.Join(tmp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		// Read-only: editors open these files, which are not to be edited.
		if err := os.WriteFile(file, files[name], 0o444); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, err1 := os.Stat(dir); err1 == nil {
			return nil // written meanwhile by another process
		}
		return err
	}
	return nil
}

func sortedValues(m map[string]string) []string {
	return slices.Sorted(maps.Values(m))
}

func sortedKeys[M ~map[string]V, V any](m M) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
