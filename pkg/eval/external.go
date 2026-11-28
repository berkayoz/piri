package eval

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

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/resolve"
)

// External files are Starlark files that don't belong to a package: a
// Release file's transforms and Starlark policy files (docs/06). They run
// in the package sandbox with the same limits. `//x.star` in their load()
// statements names a file next to them (relative to the directory of the
// main file, which they can't leave); they can also load @std, @k8s and
// @crd (the CRD types of the whole package tree), but no dependencies.
//
// Their sources are embedded (Sources) so release revisions can store them
// and re-render without the files.

// Limits on embedded external sources.
const (
	MaxExternalFiles = 64
	MaxExternalBytes = 4 << 20
)

// Sources are the embedded files of an external Starlark file: the main
// file under its base name and every file it loads (transitively) with
// `//` labels, keyed by slash paths relative to the main file's directory.
type Sources map[string]string

// ReadSources reads file (relative to baseDir, or absolute) and the files
// it loads. Loaded files can't leave the main file's directory; symlinks
// can't either.
func ReadSources(baseDir, file string) (Sources, error) {
	if file == "" {
		return nil, errors.New("file is required")
	}
	p := filepath.FromSlash(file)
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, p)
	}
	root, err := os.OpenRoot(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	main := filepath.Base(p)
	if !strings.HasSuffix(main, ".star") {
		return nil, fmt.Errorf("%s: Starlark files must end in .star", file)
	}
	out := Sources{}
	total := 0
	queue := []string{main}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		if _, done := out[rel]; done {
			continue
		}
		if len(out) >= MaxExternalFiles {
			return nil, fmt.Errorf("%s: more than %d files loaded", file, MaxExternalFiles)
		}
		data, err := readConfined(root, rel)
		if err != nil {
			if rel == main {
				return nil, err
			}
			return nil, fmt.Errorf("%s: load //%s: %v", file, rel, err)
		}
		if total += len(data); total > MaxExternalBytes {
			return nil, fmt.Errorf("%s: loaded files exceed %d MiB", file, MaxExternalBytes>>20)
		}
		out[rel] = string(data)
		f, err := FileOptions.Parse(path.Join(path.Dir(file), rel), data, 0)
		if err != nil {
			return nil, err
		}
		for _, st := range f.Stmts {
			ld, ok := st.(*syntax.LoadStmt)
			if !ok {
				continue
			}
			label, _ := ld.Module.Value.(string)
			if !strings.HasPrefix(label, "//") {
				continue // @std, @k8s, @crd; anything else fails when loaded
			}
			c, err := cleanStar(label, strings.TrimPrefix(label, "//"))
			if err != nil {
				return nil, fmt.Errorf("%s: %v", ld.Module.TokenPos, err)
			}
			queue = append(queue, c)
		}
	}
	return out, nil
}

func readConfined(root *os.Root, rel string) ([]byte, error) {
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: no such file", rel)
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, pkgsrc.MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > pkgsrc.MaxFileSize {
		return nil, fmt.Errorf("%s: larger than %d MiB", rel, pkgsrc.MaxFileSize>>20)
	}
	return data, nil
}

// Files returns the embedded file names, sorted.
func (s Sources) Files() []string {
	out := make([]string, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type external struct {
	files   Sources
	main    string
	dir     string // display directory ("transforms/"), with a trailing slash
	predecl starlark.StringDict
}

func (x *external) display(rel string) string { return x.dir + rel }

// AddExternal registers an external file. id must be unique per evaluator
// (e.g. "transform.0"); file is the main file as the user wrote it
// (e.g. "transforms/sidecar.star"), used in messages; files must contain
// path.Base(file). extra adds predeclared names (e.g. violation() for
// policy files).
func (e *Evaluator) AddExternal(id, file string, files Sources, extra starlark.StringDict) (*Scope, error) {
	if _, dup := e.scopes[id]; dup || strings.ContainsAny(id, "/@") {
		return nil, fmt.Errorf("invalid external id %q", id)
	}
	main := path.Base(file)
	if _, ok := files[main]; !ok {
		return nil, fmt.Errorf("%s: source not embedded", file)
	}
	dir := path.Dir(file)
	if dir == "." {
		dir = ""
	} else {
		dir += "/"
	}
	predecl := e.predecl
	if len(extra) > 0 {
		predecl = starlark.StringDict{}
		for k, v := range e.predecl {
			predecl[k] = v
		}
		for k, v := range extra {
			predecl[k] = v
		}
	}
	types := e.CRDs
	s := &Scope{
		Label:  file,
		prefix: "@" + id + "//",
		Types:  types,
		own:    types,
		deps:   map[string]*Scope{},
		ext:    &external{files: files, main: main, dir: dir, predecl: predecl},
	}
	// External scopes have a node only for its path (the @crd cache key).
	s.Node = &resolve.Node{Path: id}
	e.scopes[id] = s
	return s, nil
}

// LoadExternal runs the main file of an external scope and returns its globals.
func (e *Evaluator) LoadExternal(s *Scope) (starlark.StringDict, error) {
	return e.loadKey(s.Filename(s.ext.main), "")
}

// ExternalCtx is the ctx of transforms and policy functions (docs/06):
// release, kube and the root package's values. There are no deps or files.
func (e *Evaluator) ExternalCtx(vals starlark.Value, rel Release) starlark.Value {
	v := e.opts.Profile.Version
	if vals == nil {
		vals = starlark.None
	}
	ctx := starlarkstruct.FromStringDict(starlark.String("ctx"), starlark.StringDict{
		"values": vals,
		"release": starlarkstruct.FromStringDict(starlark.String("release"), starlark.StringDict{
			"name":      starlark.String(rel.Name),
			"namespace": starlark.String(rel.Namespace),
		}),
		"kube": starlarkstruct.FromStringDict(starlark.String("kube"), starlark.StringDict{
			"version": starlarkstruct.FromStringDict(starlark.String("version"), starlark.StringDict{
				"major":  starlark.MakeUint64(v.Major()),
				"minor":  starlark.MakeUint64(v.Minor()),
				"patch":  starlark.MakeUint64(v.Patch()),
				"string": starlark.String(v.String()),
			}),
			"has": starlark.NewBuiltin("ctx.kube.has", e.kubeHas),
		}),
	})
	ctx.Freeze()
	return ctx
}
