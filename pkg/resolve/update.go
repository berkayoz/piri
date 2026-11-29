package resolve

import (
	"context"
	"fmt"
	"path/filepath"

	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
)

// Update resolves the version constraints of every OCI dependency of the
// package in dir — its own and those of its path: dependencies — to the
// highest matching versions, and returns the lockfile that pins them
// (docs/03 "piri deps update"). Transitive dependencies of OCI packages
// come from the lockfile embedded in each package, so they are never
// re-resolved. The packages are fetched into the cache.
func (r *Resolver) Update(ctx context.Context, dir string) (*lock.File, error) {
	root, err := pkgsrc.Open(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	secs, err := Sections(root)
	if err != nil {
		return nil, err
	}
	lf := &lock.File{LockVersion: lock.Version, ManifestDigest: lock.ManifestDigest(secs), Packages: map[string]*lock.Entry{}}
	if err := r.update(ctx, root, "", lf, []string{root.Dir}); err != nil {
		return nil, err
	}
	return lf, lf.Validate()
}

func (r *Resolver) update(ctx context.Context, pkg *pkgsrc.Package, path string, lf *lock.File, stack []string) error {
	for i, d := range pkg.Manifest.Spec.Dependencies {
		field := fmt.Sprintf("%s: spec.dependencies[%d] (%s)", pkg.Source, i, d.Name)
		p := join(path, d.Name)
		switch {
		case d.Helm != nil:
			return fmt.Errorf("%s: Helm chart dependencies are not supported (the Helm bridge is postponed)", field)
		case d.Ref != "":
			if err := r.lockRef(ctx, field, p, d.Ref, d.Version, lf); err != nil {
				return err
			}
		default:
			if len(stack) > MaxDepth {
				return fmt.Errorf("%s: dependency depth limit of %d exceeded", field, MaxDepth)
			}
			if filepath.IsAbs(d.Path) {
				return fmt.Errorf("%s: path %q must be relative to the package", field, d.Path)
			}
			cd := filepath.Join(pkg.Dir, filepath.FromSlash(d.Path))
			if contains(stack, cd) {
				return fmt.Errorf("%s: dependency cycle through %s", field, cd)
			}
			child, err := pkgsrc.Open(cd)
			if err != nil {
				return fmt.Errorf("%s: %v", field, err)
			}
			err = r.update(ctx, child, p, lf, append(stack, cd))
			child.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// lockRef pins one OCI dependency at alias path p, plus its transitive
// dependencies from its embedded lockfile.
func (r *Resolver) lockRef(ctx context.Context, field, p, ref, constraint string, lf *lock.File) error {
	s, err := r.store()
	if err != nil {
		return err
	}
	pr, err := registry.ParseRef(ref)
	if err != nil {
		return fmt.Errorf("%s: %v", field, err)
	}
	var version string
	switch {
	case pr.Tag == "" && pr.Digest == "" && constraint == "":
		return fmt.Errorf("%s: %s needs a version constraint (version: ^1.2.0) or a tag", field, ref)
	case pr.Tag == "" && pr.Digest == "":
		if pr, version, err = s.ResolveVersion(ctx, pr, constraint); err != nil {
			return fmt.Errorf("%s: %v", field, err)
		}
	default:
		if pr, err = s.Pin(ctx, pr); err != nil {
			return fmt.Errorf("%s: %v", field, err)
		}
	}
	pkg, err := s.Package(ctx, pr)
	if err != nil {
		return fmt.Errorf("%s: %v", field, err)
	}
	m := pkg.Manifest
	if version == "" {
		version = m.Metadata.Version
	} else if version != m.Metadata.Version {
		return fmt.Errorf("%s: tag %s of %s contains version %s", field, registry.TagForVersion(version), pr.Repo(), m.Metadata.Version)
	}
	if constraint != "" {
		if err := checkVersion(m, constraint); err != nil {
			return fmt.Errorf("%s: %v", field, err)
		}
	}
	// Fetch the code too, so deps update leaves a complete cache and
	// fails early on a broken package.
	if _, _, err := s.Files(ctx, pkg); err != nil {
		return fmt.Errorf("%s: %v", field, err)
	}
	lf.Packages[p] = &lock.Entry{Ref: pr.Repo(), Version: version, Digest: pr.Digest}

	var needs bool
	for _, d := range m.Spec.Dependencies {
		if d.Path != "" {
			return fmt.Errorf("%s: published package %s has a path: dependency (%s)", field, pr, d.Name)
		}
		needs = true
	}
	if !needs {
		return nil
	}
	if pkg.Lock == nil {
		return fmt.Errorf("%s: %s has dependencies but no embedded lockfile", field, pr)
	}
	for _, q := range pkg.Lock.Paths() {
		e := *pkg.Lock.Packages[q]
		lf.Packages[p+"/"+q] = &e
	}
	return nil
}
