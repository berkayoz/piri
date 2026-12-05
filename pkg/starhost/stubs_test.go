package starhost

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/hostapi/hosttest"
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

// Like mypy's stubtest: the generated interface files declare the types
// piri's evaluator checks with.
func TestInterfacesMatchTypes(t *testing.T) {
	ex := copyExamples(t)
	dir := filepath.Join(ex, "podinfo")
	req, err := hosttest.Request(dir, Marker)
	if err != nil {
		t.Fatal(err)
	}
	d, err := describe(context.Background(), req.Root, Options{CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range d.resp.Diagnostics {
		t.Errorf("diagnostic: %+v", x)
	}
	ld, err := hosttest.Loader(req, d.resp)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for key, m := range d.gen.modules {
		repo, rel := key[0], key[1]
		var file string
		switch repo {
		case repoK8s, repoStd, repoPiri:
			file = d.sharedFile(repo, rel)
		case repoCRD:
			file = d.pkgFile("crd/" + rel)
		default:
			file = d.pkgFile(rel)
		}
		mod, err := ld.Load(filepath.FromSlash(file))
		if err != nil {
			t.Fatal(err)
		}
		if errs := mod.Errors(); len(errs) > 0 {
			t.Errorf("%s: %v", file, errs[0])
			continue
		}
		for _, x := range stubgen.CompareModule(m, mod) {
			t.Errorf("%s: %s", file, x)
		}
		n++
	}
	if n < 10 {
		t.Errorf("compared %d modules", n)
	}
}

// The examples' files type-check against the driver's description, as
// starlark-lsp check sees them, without the starlark-lsp binary.
func TestCheckExamples(t *testing.T) {
	isolate(t)
	ex := copyExamples(t)
	cache := t.TempDir()
	ents, err := os.ReadDir(ex)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		n++
		t.Run(e.Name(), func(t *testing.T) {
			req, err := hosttest.Request(filepath.Join(ex, e.Name()), Marker)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := Handler(Options{CacheDir: cache})(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			errs, err := hosttest.Check(req, resp)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range errs {
				t.Errorf("%s: %s", e.Pos, e.Msg)
			}
		})
	}
	if n < 6 {
		t.Errorf("checked %d examples", n)
	}

	// Type errors are reported where they are.
	dir := filepath.Join(ex, "webapp")
	web := filepath.Join(dir, "lib", "web.star")
	data, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), "metadata = {", "metadatta = {", 1)
	if src == string(data) {
		t.Fatal("web.star changed; update the test")
	}
	writeFile(t, web, src)
	req, err := hosttest.Request(dir, Marker)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Handler(Options{CacheDir: cache})(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	errs, err := hosttest.Check(req, resp)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Count(src[:strings.Index(src, "metadatta")], "\n") + 1
	if len(errs) != 1 || errs[0].Pos.Filename() != web || int(errs[0].Pos.Line) != line || !strings.Contains(errs[0].Msg, "unexpected keyword argument: metadatta") {
		t.Errorf("check webapp with an error: %v", errs)
	}
}
