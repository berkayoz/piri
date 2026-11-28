package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piri.dev/piri/pkg/pkgsrc"
)

const manifestYAML = `apiVersion: piri.dev/v1alpha1
kind: Package
metadata:
  name: demo
  version: 1.0.0
`

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func build(t *testing.T, dir string) *Archive {
	t.Helper()
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer pkg.Close()
	a, err := Build(pkg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestBuildReproducible(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "")
	files := map[string]string{
		"piri.yaml":           manifestYAML,
		"main.star":           "def main(ctx):\n    return []\n",
		"lib/a.star":          "x = 1\n",
		"files/conf.txt":      "hello\n",
		"tests/x_test.star":   "def test_x(t):\n    pass\n",
		".git/HEAD":           "ref: refs/heads/main\n",
		"demo-0.9.0.piri.tgz": "old",
	}
	a, b := t.TempDir(), t.TempDir()
	writeTree(t, a, files)
	writeTree(t, b, files)
	// Different mtimes and permissions must not change the archive.
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(filepath.Join(b, "main.star"), old, old)
	os.Chmod(filepath.Join(b, "lib/a.star"), 0o600)

	x, y := build(t, a), build(t, b)
	if !bytes.Equal(x.Data, y.Data) || x.Digest != y.Digest {
		t.Fatalf("archives differ: %s vs %s", x.Digest, y.Digest)
	}
	want := "files/conf.txt lib/a.star main.star piri.yaml"
	if got := strings.Join(x.Files, " "); got != want {
		t.Fatalf("files = %s, want %s", got, want)
	}

	// Headers are normalized.
	zr, err := gzip.NewReader(bytes.NewReader(x.Data))
	if err != nil {
		t.Fatal(err)
	}
	if !zr.ModTime.IsZero() && zr.ModTime.Unix() != 0 || zr.Name != "" {
		t.Fatalf("gzip header has mtime %v / name %q", zr.ModTime, zr.Name)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.ModTime.Unix() != 0 || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || h.Mode != 0o644 {
			t.Fatalf("%s: header not normalized: %+v", h.Name, h)
		}
	}
}

func TestSourceDateEpoch(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"piri.yaml": manifestYAML})
	t.Setenv("SOURCE_DATE_EPOCH", "")
	a := build(t, dir)
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	b := build(t, dir)
	if a.Digest == b.Digest {
		t.Fatal("SOURCE_DATE_EPOCH had no effect")
	}
	zr, _ := gzip.NewReader(bytes.NewReader(b.Data))
	h, err := tar.NewReader(zr).Next()
	if err != nil || h.ModTime.Unix() != 1700000000 {
		t.Fatalf("mtime = %v, %v", h.ModTime, err)
	}
	t.Setenv("SOURCE_DATE_EPOCH", "soon")
	pkg, _ := pkgsrc.Open(dir)
	defer pkg.Close()
	if _, err := Build(pkg, Options{}); err == nil {
		t.Fatal("bad SOURCE_DATE_EPOCH accepted")
	}
}

func TestExecutableMode(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"piri.yaml": manifestYAML, "files/run.sh": "#!/bin/sh\n"})
	os.Chmod(filepath.Join(dir, "files/run.sh"), 0o700)
	a := build(t, dir)
	m, err := Extract(a.Data)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := fs.Stat(m, "files/run.sh")
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", st.Mode())
	}
}

func TestPiriignore(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"piri.yaml": manifestYAML,
		".piriignore": `# comment
*.bak
/docs/
!docs/keep.md
build/
files/**/secret*
\#literal
`,
		"main.bak":             "x",
		"lib/old.bak":          "x",
		"docs/a.md":            "x",
		"docs/keep.md":         "x", // inside an excluded dir: stays excluded
		"sub/docs/b.md":        "x", // /docs/ is anchored
		"sub/build/out":        "x", // build/ matches at any depth
		"files/a/b/secret.txt": "x",
		"files/secretive":      "x", // ** matches zero dirs: excluded
		"files/public.txt":     "x",
		"#literal":             "x",
	})
	a := build(t, dir)
	want := "files/public.txt piri.yaml sub/docs/b.md"
	if got := strings.Join(a.Files, " "); got != want {
		t.Fatalf("files = %s, want %s", got, want)
	}
}

func TestIgnoreNegation(t *testing.T) {
	ig, err := ParseIgnore("*.txt\n!keep.txt\n")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{"a.txt": true, "x/keep.txt": false, "keep.txt": false, "a.md": false} {
		if got := ig.Ignored(path); got != want {
			t.Errorf("Ignored(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestExtractRoundTrip(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"piri.yaml": manifestYAML, "lib/a.star": "x = 1\n", "lib/deep/b.star": "y = 2\n"})
	a := build(t, dir)
	pkg, err := Load(a.Data, "demo.piri.tgz")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Digest != a.Digest || pkg.Dir != "" || pkg.Manifest.Metadata.Name != "demo" {
		t.Fatalf("package = %+v", pkg)
	}
	files, err := pkg.Walk()
	if err != nil || strings.Join(files, " ") != "lib/a.star lib/deep/b.star piri.yaml" {
		t.Fatalf("walk = %v, %v", files, err)
	}
	data, err := pkg.ReadFile("lib/deep/b.star")
	if err != nil || string(data) != "y = 2\n" {
		t.Fatalf("read = %q, %v", data, err)
	}
	// Rebuilding from the extracted tree gives the same archive.
	b, err := Build(pkg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if b.Digest != a.Digest {
		t.Fatalf("rebuild digest %s != %s", b.Digest, a.Digest)
	}
}

func tarball(t *testing.T, entries ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte("x"))
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func TestExtractRejects(t *testing.T) {
	reg := func(name string) *tar.Header { return &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644} }
	cases := map[string][]*tar.Header{
		"escapes":     {reg("../evil")},
		"absolute":    {reg("/etc/passwd")},
		"unclean":     {reg("a/../b")},
		"symlink":     {{Typeflag: tar.TypeSymlink, Name: "link", Linkname: "/etc/passwd"}},
		"hardlink":    {{Typeflag: tar.TypeLink, Name: "link", Linkname: "piri.yaml"}},
		"twice":       {reg("a"), reg("a")},
		"file is dir": {reg("a"), reg("a/b")},
	}
	for name, entries := range cases {
		if _, err := Extract(tarball(t, entries...)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Extract([]byte("not gzip")); err == nil {
		t.Error("garbage accepted")
	}
}
