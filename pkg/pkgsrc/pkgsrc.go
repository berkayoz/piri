// Package pkgsrc gives read-only, confined access to a package directory.
package pkgsrc

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"piri.dev/piri/pkg/manifest"
)

// MaxFileSize bounds any single file read from a package.
const MaxFileSize = 4 << 20

// Package is a package's files: a directory on local disk, or an
// in-memory tree from a package archive (docs/02 "Package.Files").
type Package struct {
	// Dir is the absolute package directory; empty for archives.
	Dir string
	// Source names where the package came from: the directory, the
	// archive file or the OCI reference.
	Source string
	// Digest is the sha256 digest of the package archive the files came
	// from (docs/02 "Package.Digest"); empty for directories.
	Digest   string
	Manifest *manifest.Manifest
	fsys     fs.FS
	root     *os.Root
}

// Open loads the package in dir and parses its manifest.
func Open(dir string) (*Package, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("opening package: %w", err)
	}
	p := &Package{Dir: abs, Source: dir, root: root, fsys: root.FS()}
	if err := p.load(); err != nil {
		root.Close()
		return nil, err
	}
	return p, nil
}

// FromFS loads a package from a read-only file tree, such as an extracted
// package archive. source names it in messages; digest is the archive's.
func FromFS(fsys fs.FS, source, digest string) (*Package, error) {
	p := &Package{Source: source, Digest: digest, fsys: fsys}
	if err := p.load(); err != nil {
		return nil, err
	}
	return p, nil
}

// FromManifest wraps a file tree whose manifest piri made up instead of
// reading it from piri.yaml: the package piri wraps around a Helm chart
// (docs/08).
func FromManifest(m *manifest.Manifest, fsys fs.FS, source, digest string) *Package {
	return &Package{Source: source, Digest: digest, Manifest: m, fsys: fsys}
}

func (p *Package) load() error {
	data, err := p.ReadFile(manifest.FileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s is not a piri package: no %s", p.Source, manifest.FileName)
		}
		return err
	}
	m, err := manifest.Parse(data)
	if err != nil {
		return err
	}
	p.Manifest = m
	return nil
}

// FS returns the package's files.
func (p *Package) FS() fs.FS { return p.fsys }

// Close releases the directory handle.
func (p *Package) Close() error {
	if p.root == nil {
		return nil
	}
	return p.root.Close()
}

// Clean validates a package-relative path and returns its canonical form.
func Clean(rel string) (string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return "", fmt.Errorf("invalid package path %q", rel)
	}
	c := path.Clean(rel)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("path %q escapes the package root", rel)
	}
	return c, nil
}

// ReadFile reads a package-relative file. Symlinks cannot escape the package.
func (p *Package) ReadFile(rel string) ([]byte, error) {
	c, err := Clean(rel)
	if err != nil {
		return nil, err
	}
	f, err := p.fsys.Open(c)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", c)
	}
	if st.Size() > MaxFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", c, MaxFileSize)
	}
	return io.ReadAll(io.LimitReader(f, MaxFileSize+1))
}

// Exists reports whether a package-relative file exists.
func (p *Package) Exists(rel string) bool {
	c, err := Clean(rel)
	if err != nil {
		return false
	}
	_, err = fs.Stat(p.fsys, c)
	return err == nil
}

// Glob returns sorted package-relative files under dir matching pattern
// (path.Match syntax; "**" is not supported).
func (p *Package) Glob(pattern string) ([]string, error) {
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, fmt.Errorf("bad pattern %q: %w", pattern, err)
	}
	var out []string
	err := fs.WalkDir(p.fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name != "." && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if ok, _ := path.Match(pattern, name); ok {
			out = append(out, name)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Walk lists every regular file in the package (sorted), skipping dot-dirs.
func (p *Package) Walk() ([]string, error) {
	var out []string
	err := fs.WalkDir(p.fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && name != "." && strings.HasPrefix(d.Name(), ".") {
			return fs.SkipDir
		}
		if d.Type().IsRegular() {
			out = append(out, name)
		} else if d.Type()&fs.ModeSymlink != 0 {
			// Symlinks count when they resolve to a file inside the
			// package, as ReadFile follows them; others are skipped.
			if st, err := fs.Stat(p.fsys, name); err == nil && st.Mode().IsRegular() {
				out = append(out, name)
			}
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Stat returns a package-relative file's info, following symlinks inside
// the package.
func (p *Package) Stat(rel string) (fs.FileInfo, error) {
	c, err := Clean(rel)
	if err != nil {
		return nil, err
	}
	return fs.Stat(p.fsys, c)
}

// Copy streams a package-relative file to w, without the ReadFile size
// limit (used to hash package contents).
func (p *Package) Copy(rel string, w io.Writer) (int64, error) {
	c, err := Clean(rel)
	if err != nil {
		return 0, err
	}
	f, err := p.fsys.Open(c)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(w, f)
}
