// Package resolve turns a package directory and its declared dependencies
// into a package tree (docs/02 "Resolver", docs/03 "Dependencies").
//
// M1 resolves `path:` dependencies only. OCI references (`ref:`) need the
// registry client and lockfile (M2), and Helm charts need the Helm bridge
// (M4); both fail with an error that says so.
package resolve

import (
	"fmt"
	"path/filepath"
	"strings"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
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
	// Deps maps alias to dependency, Aliases lists them in manifest order.
	Deps    map[string]*Node
	Aliases []string
	Parent  *Node
	Depth   int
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

// Resolve opens the package in dir (or a .piri.tgz archive) and its
// dependencies.
func Resolve(dir string) (*Node, error) {
	var pkg *pkgsrc.Package
	var err error
	if archive.IsArchive(dir) {
		pkg, err = archive.Open(dir)
	} else {
		pkg, err = pkgsrc.Open(dir)
	}
	if err != nil {
		return nil, err
	}
	root := &Node{Pkg: pkg, Deps: map[string]*Node{}}
	if err := resolveDeps(root, []string{pkg.Dir}); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func resolveDeps(n *Node, stack []string) error {
	for i, d := range n.Pkg.Manifest.Spec.Dependencies {
		field := fmt.Sprintf("%s: spec.dependencies[%d] (%s)", n.where(), i, d.Name)
		switch {
		case d.Helm != nil:
			return fmt.Errorf("%s: Helm chart dependencies are not supported yet (planned for M4)", field)
		case d.Ref != "":
			return fmt.Errorf("%s: OCI dependencies (%s) are not supported yet (planned for M2); use path: during development", field, d.Ref)
		}
		if n.Pkg.Dir == "" {
			return fmt.Errorf("%s: path dependency %q can't be resolved from %s (path dependencies only work in package directories)", field, d.Path, n.Pkg.Source)
		}
		if filepath.IsAbs(d.Path) {
			return fmt.Errorf("%s: path %q must be relative to the package", field, d.Path)
		}
		dir := filepath.Join(n.Pkg.Dir, filepath.FromSlash(d.Path))
		for j, s := range stack {
			if s == dir {
				cycle := append(append([]string{}, stack[j:]...), dir)
				return fmt.Errorf("%s: dependency cycle: %s", field, strings.Join(cycle, " -> "))
			}
		}
		if n.Depth+1 > MaxDepth {
			return fmt.Errorf("%s: dependency depth limit of %d exceeded", field, MaxDepth)
		}
		pkg, err := pkgsrc.Open(dir)
		if err != nil {
			return fmt.Errorf("%s: %v", field, err)
		}
		child := &Node{Alias: d.Name, Pkg: pkg, Deps: map[string]*Node{}, Parent: n, Depth: n.Depth + 1}
		child.Path = d.Name
		if n.Path != "" {
			child.Path = n.Path + "/" + d.Name
		}
		// Register before recursing so Close releases it on error.
		n.Deps[d.Name] = child
		n.Aliases = append(n.Aliases, d.Name)
		if d.Version != "" {
			if err := checkVersion(pkg.Manifest, d.Version); err != nil {
				return fmt.Errorf("%s: %v", field, err)
			}
		}
		if err := resolveDeps(child, append(stack, dir)); err != nil {
			return err
		}
	}
	return nil
}

func (n *Node) where() string {
	if n.Path == "" {
		return manifest.FileName
	}
	return n.Label() + " " + manifest.FileName
}
