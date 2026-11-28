// Package resolve turns a package reference and its declared dependencies
// into a package tree (docs/02 "Resolver", docs/03 "Dependencies").
//
// The root can be a directory, a .piri.tgz archive or an OCI reference.
// `path:` dependencies are opened from disk; `ref:` (OCI) dependencies come
// only from piri.lock, pinned by digest, through the content-addressed
// cache: a directory's own piri.lock, or the lockfile embedded in an
// archive or a published package. `helm:` dependencies are Helm charts,
// pinned in piri.lock like OCI packages and fetched from OCI registries or
// chart repositories (docs/08). A root can also be a Helm chart, which is
// wrapped in a package that renders it (docs/08 "Installing a Helm chart
// directly").
package resolve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/cache"
	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
)

// MaxDepth bounds the dependency tree (docs/04 "Resource limits").
const MaxDepth = 16

// Node is one package in the tree.
type Node struct {
	// Alias is the name the parent uses (empty for the root).
	Alias string
	// Path is the alias path from the root ("redis/common"), as piri.lock
	// keys packages; empty for the root.
	Path string
	Pkg  *pkgsrc.Package
	// Ref is the pinned OCI reference of a package that came from a
	// registry (oci://host/repo:tag@sha256:...); empty otherwise.
	Ref string
	// Digest is the OCI manifest digest of a package from a registry, or
	// the archive sha256 of a Helm chart from a chart repository.
	Digest string
	// RepoRef is the pinned reference of a Helm chart from a chart
	// repository (https://charts.example.com/name:1.2.3), or of the
	// package wrapped around one.
	RepoRef string
	// Chart is the Helm chart of a helm: dependency (docs/08); its Pkg is
	// a package piri makes up, with no code. Helm is the dependency's
	// declaration.
	Chart *helmcompat.Chart
	Helm  *manifest.HelmDep
	// Deps maps alias to dependency, Aliases lists them in manifest order.
	Deps    map[string]*Node
	Aliases []string
	Parent  *Node
	Depth   int
	// Lock is the lockfile the tree was resolved with (root only; nil if
	// the tree has no OCI dependencies and no lockfile).
	Lock *lock.File
}

// Manifest returns the node's manifest.
func (n *Node) Manifest() *manifest.Manifest { return n.Pkg.Manifest }

// Label is "name@version".
func (n *Node) Label() string {
	m := n.Pkg.Manifest
	return m.Metadata.Name + "@" + m.Metadata.Version
}

// IsLibrary reports whether the package is a library.
func (n *Node) IsLibrary() bool { return n.Pkg.Manifest.Spec.Type == manifest.TypeLibrary }

// Walk calls fn for every node, depth first, parents before children, in
// manifest order.
func (n *Node) Walk(fn func(*Node) error) error {
	if err := fn(n); err != nil {
		return err
	}
	for _, a := range n.Aliases {
		if err := n.Deps[a].Walk(fn); err != nil {
			return err
		}
	}
	return nil
}

// Close releases every package in the tree.
func (n *Node) Close() {
	_ = n.Walk(func(x *Node) error { x.Pkg.Close(); return nil })
}

// Resolver resolves package references. The zero value uses the default
// cache directory and registry credentials, created on first OCI use. A
// Resolver is safe for concurrent use.
type Resolver struct {
	// CacheDir is the blob cache ("" for the default, $XDG_CACHE_HOME/piri).
	CacheDir string
	// Registry configures registry access.
	Registry registry.Options
	// Store, if set, is used instead of one built from CacheDir and Registry.
	Store *registry.Store
	// Version is a version constraint for a root OCI reference that has
	// no tag or digest (--version).
	Version string
	// Resolved, if set, is told when a tag or version constraint is
	// resolved to a pinned reference (docs/11: --version resolution is
	// logged).
	Resolved func(from, to string)
	// HTTP is the client for Helm chart repositories (nil: a default).
	HTTP *http.Client
	// AllowNondeterministic applies to a directly installed Helm chart
	// (docs/08 "Non-deterministic charts").
	AllowNondeterministic bool
	// Verify, if set, is called for every package that came from a
	// registry, before its code is used (signature verification).
	Verify func(ctx context.Context, n *Node, p *registry.Package) error
	// Offline, if set, keeps the resolver from contacting registries: it
	// reads registry packages from the cache only, and one that isn't
	// cached is an error wrapping registry.ErrNotCached. It applies when
	// the resolver creates its store (Store is nil).
	Offline bool
	// Unavailable, if set, is called instead of failing when a
	// dependency can't be opened: a registry package that can't be
	// fetched (or, Offline, isn't cached), or a path: dependency whose
	// directory or piri.yaml can't be read. The dependency is left out
	// of the tree: its parent's Deps and Aliases don't have it. Tools
	// that describe a package as well as they can (piri starlark-host)
	// set it; commands that use the tree don't.
	Unavailable func(parent *Node, dep manifest.Dependency, err error)

	once     sync.Once
	storeErr error
}

// store returns the registry store, creating it on first use.
func (r *Resolver) store() (*registry.Store, error) {
	r.once.Do(func() {
		switch {
		case r.Store != nil:
		case r.Offline:
			var c *cache.Cache
			if c, r.storeErr = cache.New(r.CacheDir); r.storeErr == nil {
				r.Store = &registry.Store{Cache: c}
			}
		default:
			r.Store, r.storeErr = registry.NewStore(r.CacheDir, r.Registry)
		}
	})
	return r.Store, r.storeErr
}

// RegistryStore returns the store the resolver uses (created on first use).
func (r *Resolver) RegistryStore() (*registry.Store, error) { return r.store() }

// Resolve opens the package in dir (or a .piri.tgz archive) and its
// dependencies, with the default resolver.
func Resolve(dir string) (*Node, error) {
	return (&Resolver{}).Resolve(context.Background(), dir)
}

// Resolve opens a package — a directory, a .piri.tgz archive or an
// oci:// reference — and its dependency tree.
func (r *Resolver) Resolve(ctx context.Context, ref string) (*Node, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	root, lf, err := r.openRoot(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(root.Aliases) > 0 {
		return root, nil // a wrapped chart, resolved already
	}
	if err := r.checkLock(root, lf); err != nil {
		root.Close()
		return nil, err
	}
	root.Lock = lf
	id := root.Pkg.Dir
	if id == "" {
		id = root.Pkg.Digest
	}
	if err := r.resolveDeps(ctx, root, lf, []string{id}); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func (r *Resolver) openRoot(ctx context.Context, ref string) (*Node, *lock.File, error) {
	if src, version, ok := helmcompat.ParseRepoRef(ref); ok {
		if version != "" && r.Version != "" {
			return nil, nil, fmt.Errorf("%s: give a version in the reference or --version, not both", ref)
		}
		if version == "" {
			version = r.Version
		}
		return r.openChartRoot(ctx, src, version)
	}
	if helmcompat.IsLocalChart(ref) {
		ch, err := helmcompat.LoadPath(ref)
		if err != nil {
			return nil, nil, err
		}
		return r.wrapLocal(ch, ref)
	}
	switch {
	case registry.IsRef(ref):
		n, p, err := r.fetch(ctx, ref, r.Version)
		if err != nil {
			return nil, nil, err
		}
		return n, p.Lock, nil
	case archive.IsArchive(ref):
		pkg, err := archive.Open(ref)
		if err != nil {
			return nil, nil, err
		}
		lf, err := packagedLock(pkg)
		if err != nil {
			return nil, nil, err
		}
		return &Node{Pkg: pkg, Deps: map[string]*Node{}}, lf, nil
	default:
		pkg, err := pkgsrc.Open(ref)
		if err != nil {
			return nil, nil, err
		}
		lf, err := lock.Read(pkg.Dir)
		if err != nil {
			pkg.Close()
			return nil, nil, err
		}
		return &Node{Pkg: pkg, Deps: map[string]*Node{}}, lf, nil
	}
}

// packagedLock reads the piri.lock inside an archive, if any.
func packagedLock(pkg *pkgsrc.Package) (*lock.File, error) {
	if !pkg.Exists(lock.FileName) {
		return nil, nil
	}
	data, err := pkg.ReadFile(lock.FileName)
	if err != nil {
		return nil, err
	}
	lf, err := lock.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", pkg.Source, err)
	}
	return lf, nil
}

// fetch resolves an OCI reference (pinning tags and constraints), fetches
// the package and returns it as a node.
func (r *Resolver) fetch(ctx context.Context, ref, constraint string) (*Node, *registry.Package, error) {
	s, err := r.store()
	if err != nil {
		return nil, nil, err
	}
	pr, err := registry.ParseRef(ref)
	if err != nil {
		return nil, nil, err
	}
	from := ref
	switch {
	case pr.Digest == "" && pr.Tag == "" && constraint != "":
		from = ref + " " + constraint
		pr, _, err = s.ResolveVersion(ctx, pr, constraint)
	case constraint != "" && pr.Digest == "":
		return nil, nil, fmt.Errorf("%s: give a tag or --version, not both", ref)
	default:
		pr, err = s.Pin(ctx, pr)
	}
	if err != nil {
		return nil, nil, err
	}
	if r.Resolved != nil && !strings.Contains(ref, "@") {
		r.Resolved(from, pr.String())
	}
	f, err := r.Fetcher()
	if err != nil {
		return nil, nil, err
	}
	if ch, err := f.OCIChart(ctx, pr); err != nil {
		return nil, nil, err
	} else if ch != nil {
		pin := helmcompat.Pin{Version: ch.Version, Digest: pr.Digest, Ref: pr.String()}
		if err := r.verifyChart(ctx, pin); err != nil {
			return nil, nil, err
		}
		src := helmcompat.Source{Repo: strings.TrimSuffix(pr.Repo(), "/"+lastSegment(pr.Repository)), Chart: lastSegment(pr.Repository)}
		root, _, err := wrapChart(ch, src, pin, r.AllowNondeterministic)
		return root, &registry.Package{Ref: pr}, err
	}
	return r.fetchPinned(ctx, pr)
}

func (r *Resolver) fetchPinned(ctx context.Context, pr registry.Ref) (*Node, *registry.Package, error) {
	s, err := r.store()
	if err != nil {
		return nil, nil, err
	}
	p, err := s.Package(ctx, pr)
	if err != nil {
		return nil, nil, err
	}
	n := &Node{Ref: pr.String(), Digest: pr.Digest, Deps: map[string]*Node{}}
	if r.Verify != nil {
		if err := r.Verify(ctx, n, p); err != nil {
			return nil, nil, err
		}
	}
	files, _, err := s.Files(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	n.Pkg = files
	return n, p, nil
}

// Sections returns the dependencies sections a root's lockfile covers: the
// root's and, recursively, those of its path: dependencies.
func Sections(root *pkgsrc.Package) ([]lock.Section, error) {
	var out []lock.Section
	var walk func(pkg *pkgsrc.Package, path string, stack []string) error
	walk = func(pkg *pkgsrc.Package, path string, stack []string) error {
		out = append(out, lock.Section{Path: path, Deps: pkg.Manifest.Spec.Dependencies})
		if len(stack) > MaxDepth {
			return fmt.Errorf("dependency depth limit of %d exceeded", MaxDepth)
		}
		for _, d := range pkg.Manifest.Spec.Dependencies {
			if d.Path == "" || pkg.Dir == "" || filepath.IsAbs(d.Path) {
				continue
			}
			dir := filepath.Join(pkg.Dir, filepath.FromSlash(d.Path))
			if contains(stack, dir) {
				continue // reported by resolveDeps
			}
			child, err := pkgsrc.Open(dir)
			if err != nil {
				continue // reported by resolveDeps
			}
			err = walk(child, join(path, d.Name), append(stack, dir))
			child.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(root, "", []string{root.Dir})
	return out, err
}

// hasLockedDeps reports whether any section has a dependency the lockfile
// must pin.
func hasLockedDeps(secs []lock.Section) bool {
	for _, s := range secs {
		for _, d := range s.Deps {
			if d.Ref != "" || d.Helm != nil {
				return true
			}
		}
	}
	return false
}

// CheckLock reports whether the package directory's piri.lock is present
// when needed and up to date, without fetching anything.
func CheckLock(dir string) error {
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		return err
	}
	defer pkg.Close()
	lf, err := lock.Read(pkg.Dir)
	if err != nil {
		return err
	}
	return (&Resolver{}).checkLock(&Node{Pkg: pkg}, lf)
}

// ErrLockOutOfDate is returned when piri.lock doesn't match piri.yaml.
var ErrLockOutOfDate = errors.New("lockfile out of date")

// checkLock fails when the tree needs a lockfile and has none, or when the
// lockfile was resolved from different dependencies (docs/03: every
// command except deps update fails with "lockfile out of date").
func (r *Resolver) checkLock(root *Node, lf *lock.File) error {
	secs, err := Sections(root.Pkg)
	if err != nil {
		return err
	}
	where := root.Pkg.Source
	if lf == nil {
		if hasLockedDeps(secs) {
			if root.Pkg.Dir != "" {
				return fmt.Errorf("%s has OCI dependencies but no %s; run piri deps update", where, lock.FileName)
			}
			return fmt.Errorf("%s has OCI dependencies but contains no %s", where, lock.FileName)
		}
		return nil
	}
	if lf.ManifestDigest != lock.ManifestDigest(secs) {
		if root.Pkg.Dir != "" {
			return fmt.Errorf("%s: %w: the dependencies in %s changed since it was written; run piri deps update", filepath.Join(where, lock.FileName), ErrLockOutOfDate, manifest.FileName)
		}
		return fmt.Errorf("%s: %w: its %s doesn't match its %s", where, ErrLockOutOfDate, lock.FileName, manifest.FileName)
	}
	return nil
}

func (r *Resolver) resolveDeps(ctx context.Context, n *Node, lf *lock.File, stack []string) error {
	for i, d := range n.Pkg.Manifest.Spec.Dependencies {
		field := fmt.Sprintf("%s: spec.dependencies[%d] (%s)", n.where(), i, d.Name)
		if n.Depth+1 > MaxDepth {
			return fmt.Errorf("%s: dependency depth limit of %d exceeded", field, MaxDepth)
		}
		path := join(n.Path, d.Name)
		var child *Node
		var id string
		switch {
		case d.Helm != nil:
			c, err := r.fetchChart(ctx, field, path, d, lf)
			if err != nil {
				return err
			}
			child = c
			id = c.Digest
		case d.Ref != "":
			var e *lock.Entry
			if lf != nil {
				e = lf.Packages[path]
			}
			if e == nil {
				return fmt.Errorf("%s: %s has no entry for %q; run piri deps update", field, lock.FileName, path)
			}
			if e.Ref == "" || !sameRepo(e.Ref, d.Ref) {
				return fmt.Errorf("%s: %s pins %s to %s, but piri.yaml says %s; run piri deps update", field, lock.FileName, path, e.Ref, d.Ref)
			}
			pr, err := registry.ParseRef(e.Ref)
			if err != nil {
				return fmt.Errorf("%s: %s: %v", field, lock.FileName, err)
			}
			pr.Tag, pr.Digest = registry.TagForVersion(e.Version), e.Digest
			if id = e.Digest; contains(stack, id) {
				return fmt.Errorf("%s: dependency cycle through %s", field, pr)
			}
			c, _, err := r.fetchPinned(ctx, pr)
			if err != nil {
				if r.Unavailable != nil {
					r.Unavailable(n, d, fmt.Errorf("%s: %w", field, err))
					continue
				}
				return fmt.Errorf("%s: %v", field, err)
			}
			child = c
			if v := child.Manifest().Metadata.Version; v != e.Version {
				child.Pkg.Close()
				return fmt.Errorf("%s: %s pins version %s, but %s contains %s", field, lock.FileName, e.Version, pr, v)
			}
		default:
			if n.Pkg.Dir == "" {
				return fmt.Errorf("%s: path dependency %q can't be resolved from %s (path dependencies only work in package directories)", field, d.Path, n.Pkg.Source)
			}
			if filepath.IsAbs(d.Path) {
				return fmt.Errorf("%s: path %q must be relative to the package", field, d.Path)
			}
			id = filepath.Join(n.Pkg.Dir, filepath.FromSlash(d.Path))
			for j, s := range stack {
				if s == id {
					cycle := append(append([]string{}, stack[j:]...), id)
					return fmt.Errorf("%s: dependency cycle: %s", field, strings.Join(cycle, " -> "))
				}
			}
			pkg, err := pkgsrc.Open(id)
			if err != nil {
				if r.Unavailable != nil {
					r.Unavailable(n, d, fmt.Errorf("%s: %w", field, err))
					continue
				}
				return fmt.Errorf("%s: %v", field, err)
			}
			child = &Node{Pkg: pkg, Deps: map[string]*Node{}}
		}
		child.Alias, child.Path, child.Parent, child.Depth = d.Name, path, n, n.Depth+1
		// Register before recursing so Close releases it on error.
		n.Deps[d.Name] = child
		n.Aliases = append(n.Aliases, d.Name)
		if d.Version != "" {
			if err := checkVersion(child.Pkg.Manifest, d.Version); err != nil {
				return fmt.Errorf("%s: %v", field, err)
			}
		}
		if err := r.resolveDeps(ctx, child, lf, append(stack, id)); err != nil {
			return err
		}
	}
	return nil
}

// sameRepo compares two OCI references by repository, ignoring tag and
// digest (a dependency's ref may name a tag; the lock pins a digest).
func sameRepo(a, b string) bool {
	ra, err1 := registry.ParseRef(a)
	rb, err2 := registry.ParseRef(b)
	return err1 == nil && err2 == nil && ra.Repo() == rb.Repo()
}

func join(parent, alias string) string {
	if parent == "" {
		return alias
	}
	return parent + "/" + alias
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (n *Node) where() string {
	if n.Path == "" {
		return manifest.FileName
	}
	return n.Label() + " " + manifest.FileName
}
