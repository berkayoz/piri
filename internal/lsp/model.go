package lsp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/kubedocs"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/stdlib"
)

// model is what the server knows about one package: its dependency tree,
// Kubernetes types and docs, values schemas and CRD types. It is built
// from the files on disk and rebuilt after a save.
type model struct {
	dir    string // package root
	root   *scopeInfo
	bundle *types.Bundle
	docs   *types.DocBundle
	minor  string
	apis   []string // the profile's API versions and kinds
	// defName maps bundle types to their OpenAPI definition names.
	defName map[*types.TypeDef]string
	// conv names the checker's types of fields (fieldTypes).
	convOnce sync.Once
	conv     *typed.Converter
	// err is the first problem building the model (the model may still be
	// partly usable).
	err   error
	stale bool

	// ev evaluates the package tree: it runs the modules that analyzed
	// files load, and checks their types. It isn't safe for concurrent
	// use: hold mu. tree stays open while the model is used.
	mu     sync.Mutex
	ev     *eval.Evaluator
	tree   *resolve.Node
	scopes map[*scopeInfo]*eval.Scope
	// analyses caches the last analysis of each file (view.go).
	analyses map[string]*cachedAnalysis
}

// close releases the package tree.
func (m *model) close() {
	if m.tree != nil {
		m.tree.Close()
		m.tree = nil
	}
}

// scopeInfo is one package of the tree.
type scopeInfo struct {
	label    string
	dir      string // package files on disk (extracted for registry packages)
	path     string // dependency alias path ("" for the root)
	manifest *manifest.Manifest
	library  bool
	deps     map[string]*scopeInfo
	aliases  []string
	// schema is the compiled values schema of an application (nil when it
	// has none or it failed to load), from schemaFile.
	schema     *schema.Schema
	schemaFile string
	schemaErr  error
	// crdTypes are the CRD types visible to the package.
	crdTypes *crd.Set
	crds     map[types.GVK]*crdInfo
}

// crdInfo locates a CRD version and holds its docs.
type crdInfo struct {
	file string // absolute path of the CRD file
	doc  int    // YAML document index within file
	docs *types.Docs
}

// resolveTimeout bounds dependency resolution (which may fetch packages).
const resolveTimeout = 30 * time.Second

func buildModel(dir string) *model {
	m := &model{dir: dir, defName: map[*types.TypeDef]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), resolveTimeout)
	defer cancel()
	tree, err := (&resolve.Resolver{}).Resolve(ctx, dir)
	if err != nil {
		m.err = err
		pkg, perr := pkgsrc.Open(dir)
		if perr != nil {
			m.err = perr
			m.loadTypes("")
			return m
		}
		// Without its dependencies; @dep loads and s.dep won't resolve.
		tree = &resolve.Node{Pkg: pkg, Deps: map[string]*resolve.Node{}}
	}
	m.tree = tree

	minor := tree.Manifest().Spec.Kube.DefaultProfile
	prof, err := profileFor(minor)
	if err != nil {
		m.setErr(err)
		prof, _ = profileFor("")
	}
	m.loadTypes(prof.Minor())
	m.apis = prof.APIs()

	ev, err := eval.New(eval.Options{Root: tree, Profile: prof})
	if err != nil {
		m.setErr(err)
	}
	m.ev = ev
	m.scopes = map[*scopeInfo]*eval.Scope{}
	scopes := map[string]*scopeInfo{}
	_ = tree.Walk(func(n *resolve.Node) error {
		sc := &scopeInfo{
			label:    n.Label(),
			dir:      n.Pkg.Dir,
			path:     n.Path,
			manifest: n.Manifest(),
			library:  n.IsLibrary(),
			deps:     map[string]*scopeInfo{},
			aliases:  n.Aliases,
			crds:     map[types.GVK]*crdInfo{},
		}
		if sc.dir == "" {
			sc.dir, err = extract(n.Pkg)
			if err != nil {
				m.setErr(fmt.Errorf("%s: %v", sc.label, err))
			}
		}
		sc.schemaFile, _ = eval.SchemaFileOf(n.Pkg)
		scopes[n.Path] = sc
		if n.Parent == nil {
			m.root = sc
		} else {
			scopes[n.Parent.Path].deps[n.Alias] = sc
		}
		return nil
	})
	if ev == nil {
		return m
	}
	// Schemas and CRD types, through the evaluator's scopes.
	var walk func(es *eval.Scope, sc *scopeInfo)
	walk = func(es *eval.Scope, sc *scopeInfo) {
		m.scopes[sc] = es
		sc.crdTypes = es.Types
		addCRDs(sc, es.CRDs, sc.dir)
		for _, alias := range sc.aliases {
			if d := es.Dep(alias); d != nil {
				addCRDs(sc, d.CRDs, sc.deps[alias].dir)
				walk(d, sc.deps[alias])
			}
		}
		if !sc.library && sc.schemaFile != "" {
			sc.schema, _, sc.schemaErr = ev.Schema(es)
		}
	}
	walk(ev.Root(), m.root)
	return m
}

func (m *model) setErr(err error) {
	if m.err == nil {
		m.err = err
	}
}

func profileFor(version string) (*profile.Profile, error) {
	if version == "" {
		avail := kubedata.Available()
		version = avail[len(avail)-1]
	}
	return profile.New(version, nil)
}

func (m *model) loadTypes(minor string) {
	if minor == "" {
		p, _ := profileFor("")
		minor = p.Minor()
	}
	m.minor = minor
	m.bundle, _ = kubedata.Load(minor)
	m.docs, _ = kubedocs.Load(minor)
	if m.bundle != nil {
		for name, td := range m.bundle.Types {
			m.defName[td] = name
		}
	}
}

func addCRDs(sc *scopeInfo, crds []*crd.CRD, dir string) {
	for _, c := range crds {
		for _, v := range c.Versions {
			g := types.GVK{Group: c.Group, Version: v.Name, Kind: c.Kind}
			if sc.crds[g] != nil {
				continue
			}
			info := &crdInfo{file: filepath.Join(dir, filepath.FromSlash(c.File)), doc: c.Index}
			if v.Schema != nil {
				info.docs = types.DocsFromOpenAPI(v.Schema)
			}
			sc.crds[g] = info
		}
	}
}

// contains reports whether file belongs to one of the model's packages.
func (m *model) contains(file string) bool {
	var found bool
	m.walk(func(sc *scopeInfo) {
		if within(sc.dir, file) {
			found = true
		}
	})
	return found
}

func (m *model) walk(fn func(*scopeInfo)) {
	if m.root == nil {
		return
	}
	var rec func(sc *scopeInfo)
	rec = func(sc *scopeInfo) {
		fn(sc)
		for _, a := range sc.aliases {
			if d := sc.deps[a]; d != nil {
				rec(d)
			}
		}
	}
	rec(m.root)
}

// scopeFor returns the package scope a file belongs to: the innermost
// package directory containing it.
func (m *model) scopeFor(file string) *scopeInfo {
	var best *scopeInfo
	m.walk(func(sc *scopeInfo) {
		if within(sc.dir, file) && (best == nil || len(sc.dir) > len(best.dir)) {
			best = sc
		}
	})
	return best
}

func within(dir, file string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, file)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// packageRoot returns the nearest directory at or above file's directory
// that holds a piri.yaml, or "".
func packageRoot(file string) string {
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, manifest.FileName)); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// Files of registry packages and of @std are written to the user cache
// directory, so editors can open them (go to definition).

func cacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "piri-lsp")
}

// extract writes a registry package's files under the cache directory,
// keyed by archive digest, once.
func extract(pkg *pkgsrc.Package) (string, error) {
	if pkg.Digest == "" {
		return "", fmt.Errorf("package has neither a directory nor a digest")
	}
	dir := filepath.Join(cacheDir(), "packages", strings.ReplaceAll(pkg.Digest, ":", "-"))
	if _, err := os.Stat(filepath.Join(dir, manifest.FileName)); err == nil {
		return dir, nil
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".extract-")
	if err != nil {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", err
		}
		if tmp, err = os.MkdirTemp(filepath.Dir(dir), ".extract-"); err != nil {
			return "", err
		}
	}
	defer os.RemoveAll(tmp)
	err = fs.WalkDir(pkg.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out := filepath.Join(tmp, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		f, err := os.Create(out)
		if err != nil {
			return err
		}
		if _, err := pkg.Copy(p, f); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	})
	if err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil && !os.IsExist(err) {
		if _, serr := os.Stat(dir); serr != nil {
			return "", err
		}
	}
	return dir, nil
}

// stdFile returns the path of a materialized @std module, or "".
func stdFile(name string) string {
	src, ok := stdlib.Source(name)
	if !ok {
		return ""
	}
	sum := sha256.New()
	for _, n := range stdlib.Names() {
		s, _ := stdlib.Source(n)
		io.WriteString(sum, n)
		sum.Write(s)
	}
	dir := filepath.Join(cacheDir(), "std", hex.EncodeToString(sum.Sum(nil))[:16])
	p := filepath.Join(dir, name+".star")
	if data, err := os.ReadFile(p); err == nil && string(data) == string(src) {
		return p
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	if err := os.WriteFile(p, src, 0o444); err != nil {
		return ""
	}
	return p
}
