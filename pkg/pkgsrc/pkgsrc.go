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

// Package is a package on local disk.
type Package struct {
	Dir      string
	Manifest *manifest.Manifest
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
	p := &Package{Dir: abs, root: root}
	data, err := p.ReadFile(manifest.FileName)
	if err != nil {
		root.Close()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s is not a piri package: no %s", dir, manifest.FileName)
		}
		return nil, err
	}
	m, err := manifest.Parse(data)
	if err != nil {
		root.Close()
		return nil, err
	}
	p.Manifest = m
	return p, nil
}

// Close releases the directory handle.
func (p *Package) Close() error { return p.root.Close() }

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
	f, err := p.root.Open(c)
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
	_, err = p.root.Stat(c)
	return err == nil
}

// Glob returns sorted package-relative files under dir matching pattern
// (path.Match syntax; "**" is not supported).
func (p *Package) Glob(pattern string) ([]string, error) {
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, fmt.Errorf("bad pattern %q: %w", pattern, err)
	}
	var out []string
	err := fs.WalkDir(p.root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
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
	err := fs.WalkDir(p.root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && name != "." && strings.HasPrefix(d.Name(), ".") {
			return fs.SkipDir
		}
		if d.Type().IsRegular() {
			out = append(out, name)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Copy streams a package-relative file to w, without the ReadFile size
// limit (used to hash package contents).
func (p *Package) Copy(rel string, w io.Writer) (int64, error) {
	c, err := Clean(rel)
	if err != nil {
		return 0, err
	}
	f, err := p.root.Open(c)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(w, f)
}
