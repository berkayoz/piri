package archive

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"
)

// MemFS is a read-only in-memory file tree (an extracted package).
type MemFS struct {
	files map[string]*memFile
	dirs  map[string][]string // dir -> sorted child names
}

type memFile struct {
	name string
	data []byte
	exec bool
}

func newMemFS() *MemFS {
	return &MemFS{files: map[string]*memFile{}, dirs: map[string][]string{".": nil}}
}

func (m *MemFS) add(name string, data []byte, exec bool) error {
	if _, ok := m.files[name]; ok {
		return fmt.Errorf("%s appears twice", name)
	}
	if _, ok := m.dirs[name]; ok {
		return fmt.Errorf("%s is both a file and a directory", name)
	}
	m.files[name] = &memFile{name: name, data: data, exec: exec}
	child := name
	for {
		dir := path.Dir(child)
		if _, ok := m.files[dir]; ok {
			return fmt.Errorf("%s is both a file and a directory", dir)
		}
		_, existed := m.dirs[dir]
		m.dirs[dir] = insertSorted(m.dirs[dir], path.Base(child))
		if existed || dir == "." {
			break
		}
		child = dir
	}
	return nil
}

func insertSorted(xs []string, x string) []string {
	i := sort.SearchStrings(xs, x)
	if i < len(xs) && xs[i] == x {
		return xs
	}
	xs = append(xs, "")
	copy(xs[i+1:], xs[i:])
	xs[i] = x
	return xs
}

// Open implements fs.FS.
func (m *MemFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if f, ok := m.files[name]; ok {
		return &openFile{f: f, r: bytes.NewReader(f.data)}, nil
	}
	if children, ok := m.dirs[name]; ok {
		return &openDir{m: m, name: name, children: children}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// Files lists every file path, sorted.
func (m *MemFS) Files() []string {
	out := make([]string, 0, len(m.files))
	for n := range m.files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

type fileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) Mode() fs.FileMode  { return i.mode }
func (i fileInfo) ModTime() time.Time { return time.Unix(0, 0).UTC() }
func (i fileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fileInfo) Sys() any           { return nil }

func (f *memFile) info() fileInfo {
	mode := fs.FileMode(0o644)
	if f.exec {
		mode = 0o755
	}
	return fileInfo{name: path.Base(f.name), size: int64(len(f.data)), mode: mode}
}

type openFile struct {
	f *memFile
	r *bytes.Reader
}

func (o *openFile) Stat() (fs.FileInfo, error) { return o.f.info(), nil }
func (o *openFile) Read(p []byte) (int, error) { return o.r.Read(p) }
func (o *openFile) Close() error               { return nil }

type openDir struct {
	m        *MemFS
	name     string
	children []string
	pos      int
}

func (d *openDir) Stat() (fs.FileInfo, error) {
	return fileInfo{name: path.Base(d.name), mode: fs.ModeDir | 0o755}, nil
}
func (d *openDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: fs.ErrInvalid}
}
func (d *openDir) Close() error { return nil }

// ReadDir implements fs.ReadDirFile.
func (d *openDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := d.children[d.pos:]
	if n > 0 && len(rest) == 0 {
		return nil, io.EOF
	}
	if n > 0 && n < len(rest) {
		rest = rest[:n]
	}
	out := make([]fs.DirEntry, len(rest))
	for i, c := range rest {
		full := c
		if d.name != "." {
			full = d.name + "/" + c
		}
		if f, ok := d.m.files[full]; ok {
			out[i] = fs.FileInfoToDirEntry(f.info())
		} else {
			out[i] = fs.FileInfoToDirEntry(fileInfo{name: c, mode: fs.ModeDir | 0o755})
		}
	}
	d.pos += len(rest)
	return out, nil
}

var _ fs.ReadDirFile = (*openDir)(nil)

// String is for debugging.
func (m *MemFS) String() string { return "memfs[" + strings.Join(m.Files(), ",") + "]" }
