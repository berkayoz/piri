package starproject

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.starlark.net/lsp"
	"go.starlark.net/lsp/project"
	"go.starlark.net/syntax"
	"go.starlark.net/types/iface"
	"go.starlark.net/types/stubgen"
)

// copyExamples copies the examples (which refer to each other) into a
// temporary directory.
func copyExamples(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	src := filepath.Join("..", "..", "examples")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && rel != "." {
				return filepath.SkipDir
			}
			return os.MkdirAll(out, 0o755)
		}
		if d.Name() == project.FileName {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// knownGaps are the errors of the language server on piri's examples
// that wait for the starlark-go fork: the label @alias for
// @alias//lib.star, and methods of CRD kinds (Kind.type(path)).
var knownGaps = regexp.MustCompile(`invalid label "@[a-z-]+": want @name//path|of type 'type\[[A-Za-z]+\]' does not have field 'type'`)

// The language server's check command, reading the files piri project
// writes, reports what piri reports for the examples: no errors, apart
// from the known gaps.
func TestExamplesCheck(t *testing.T) {
	ex := copyExamples(t)
	cache := t.TempDir()
	ents, err := os.ReadDir(ex)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(ex, e.Name())
		t.Run(e.Name(), func(t *testing.T) {
			res, err := Write(context.Background(), Options{Package: dir, CacheDir: cache})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(res.ProjectFile); err != nil {
				t.Fatal(err)
			}
			errs, err := lsp.Check([]string{dir}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range errs {
				if !knownGaps.MatchString(e.Msg) {
					t.Errorf("%s", e)
				}
			}
		})
	}
}

// Like mypy's stubtest: the generated interface files declare the types
// piri's evaluator checks with, apart from the stand-ins for what
// interface files can't declare yet (Quantity's operators, struct).
func TestInterfacesMatchTypes(t *testing.T) {
	ex := copyExamples(t)
	dir := filepath.Join(ex, "podinfo")
	res, err := Write(context.Background(), Options{Package: dir, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	projects := map[string]*project.File{}
	projectOf := func(name string) *project.File {
		p := project.Find(name)
		if projects[p] == nil {
			f, err := project.Load(p)
			if err != nil {
				t.Fatal(err)
			}
			projects[p] = f
		}
		return projects[p]
	}
	loader := &iface.Loader{
		Resolve: func(from, module string) (string, error) {
			return projectOf(from).PackageOf(from).Resolve(from, module)
		},
		Options: func(name string) *syntax.FileOptions { return projectOf(name).PackageOf(name).Options() },
	}
	n := 0
	for key, m := range res.modules {
		repo, rel := key[0], key[1]
		var file string
		switch repo {
		case repoK8s, repoStd, repoPiri:
			file = filepath.Join(res.sharedDir, sharedRepos[repo], filepath.FromSlash(rel))
		case repoCRD:
			file = filepath.Join(dir, Dir, "types", "crd", filepath.FromSlash(rel))
		default:
			file = filepath.Join(dir, filepath.FromSlash(rel))
		}
		mod, err := loader.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		if errs := mod.Errors(); len(errs) > 0 {
			t.Errorf("%s: %v", file, errs[0])
			continue
		}
		for _, d := range stubgen.CompareModule(m, mod) {
			if standIn(d) {
				continue
			}
			t.Errorf("%s: %s", file, d)
		}
		n++
	}
	if n < 10 {
		t.Errorf("compared %d modules", n)
	}
}

// standIn reports whether a difference is that of a stand-in.
func standIn(d stubgen.Difference) bool {
	return strings.Contains(d.String(), "Quantity") || strings.HasPrefix(d.Path, "struct")
}
