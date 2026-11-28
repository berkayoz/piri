package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/registry/registrytest"
)

// ociEnv is a test registry plus isolated cache and credentials.
type ociEnv struct {
	t    *testing.T
	host string
	args []string // global flags for every command
}

func newOCIEnv(t *testing.T) *ociEnv {
	host := registrytest.Start(t)
	return &ociEnv{t: t, host: host, args: []string{
		"--plain-http", host,
		"--cache-dir", t.TempDir(),
		"--registry-config", filepath.Join(t.TempDir(), "config.json"),
	}}
}

func (e *ociEnv) run(args ...string) (string, string, int) {
	e.t.Helper()
	return run(e.t, append(append([]string{}, args...), e.args...)...)
}

func (e *ociEnv) ref(path string) string { return "oci://" + e.host + "/" + path }

// publish pushes a package directory with the library API (no lint, no
// schema layer), as an independent publisher would.
func (e *ociEnv) publish(dir, repo string) string {
	e.t.Helper()
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	defer pkg.Close()
	a, err := archive.Build(pkg, archive.Options{})
	if err != nil {
		e.t.Fatal(err)
	}
	man, _ := os.ReadFile(filepath.Join(dir, "piri.yaml"))
	lf, err := lock.Read(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	art, err := registry.Build(registry.Input{Archive: a, ManifestYAML: man, Lock: lf, Created: time.Unix(0, 0)})
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := registry.NewStore(e.t.TempDir(), registry.Options{PlainHTTP: []string{e.host}, ConfigFile: filepath.Join(e.t.TempDir(), "c.json")})
	if err != nil {
		e.t.Fatal(err)
	}
	r, _ := registry.ParseRef(e.ref(repo) + ":" + pkg.Manifest.Metadata.Version)
	pinned, _, err := s.Push(context.Background(), r, art, false)
	if err != nil {
		e.t.Fatal(err)
	}
	return pinned.Digest
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func pkgYAML(name, version, typ, deps string) string {
	s := "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: " + name + "\n  version: " + version + "\nspec:\n  type: " + typ + "\n"
	if deps != "" {
		s += "  dependencies:\n" + deps
	}
	return s
}

func TestOCIDependencies(t *testing.T) {
	e := newOCIEnv(t)
	root := t.TempDir()
	// common 1.0.0 and 1.1.0; greeter 2.0.0 depends on common ~1.0.
	for _, v := range []string{"1.0.0", "1.1.0"} {
		d := filepath.Join(root, "common-"+v)
		writeFiles(t, d, map[string]string{
			"piri.yaml": pkgYAML("common", v, "library", ""),
			"lib.star":  "def tag():\n    return \"common-" + v + "\"\n",
		})
		e.publish(d, "libs/common")
	}
	greeter := filepath.Join(root, "greeter")
	writeFiles(t, greeter, map[string]string{
		"piri.yaml": pkgYAML("greeter", "2.0.0", "library", "    - name: common\n      ref: "+e.ref("libs/common")+"\n      version: ~1.0.0\n"),
		"lib.star":  "load(\"@common\", \"tag\")\ndef hello():\n    return \"hello from \" + tag()\n",
	})
	if out, errOut, code := e.run("deps", "update", greeter); code != 0 {
		t.Fatalf("deps update greeter: %s%s", out, errOut)
	}
	e.publish(greeter, "libs/greeter")

	app := filepath.Join(root, "app")
	writeFiles(t, app, map[string]string{
		"piri.yaml": pkgYAML("app", "0.1.0", "application", "    - name: greeter\n      ref: "+e.ref("libs/greeter")+"\n      version: ^2.0.0\n    - name: common\n      ref: "+e.ref("libs/common")+"\n      version: ^1.0.0\n"),
		"main.star": `load("@greeter", "hello")
load("@common", "tag")

def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "x"}, "data": {"a": hello(), "b": tag()}}]
`,
	})

	// No lockfile yet.
	if _, errOut, code := e.run("render", app); code == 0 || !strings.Contains(errOut, "run piri deps update") {
		t.Fatalf("render without lock: code %d: %s", code, errOut)
	}
	if out, errOut, code := e.run("deps", "update", app); code != 0 || !strings.Contains(out, "3 package(s)") {
		t.Fatalf("deps update: %s%s", out, errOut)
	}
	lf, err := lock.Read(app)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lf.Paths(), " "); got != "common greeter greeter/common" {
		t.Fatalf("lock paths = %s", got)
	}
	if lf.Packages["common"].Version != "1.1.0" || lf.Packages["greeter/common"].Version != "1.0.0" {
		t.Fatalf("versions: %+v %+v", lf.Packages["common"], lf.Packages["greeter/common"])
	}

	// Two versions of common side by side (docs/03 "Isolation").
	out, errOut, code := e.run("render", app)
	if code != 0 {
		t.Fatalf("render: %s", errOut)
	}
	if !strings.Contains(out, "a: hello from common-1.0.0") || !strings.Contains(out, "b: common-1.1.0") {
		t.Fatalf("render output:\n%s", out)
	}

	out, _, code = e.run("deps", "list", app)
	if code != 0 || !strings.Contains(out, "└── common common@1.1.0 (library) oci://") || !strings.Contains(out, "│   └── common common@1.0.0") {
		t.Fatalf("deps list:\n%s", out)
	}

	// A fresh cache works from the lockfile alone (deps build).
	e2 := &ociEnv{t: t, host: e.host, args: []string{"--plain-http", e.host, "--cache-dir", t.TempDir(), "--registry-config", e.args[5]}}
	if out, errOut, code := e2.run("deps", "build", app); code != 0 || !strings.Contains(out, "3 package(s)") {
		t.Fatalf("deps build: %s%s", out, errOut)
	}

	// Changing the dependencies makes the lock stale.
	man := pkgYAML("app", "0.1.0", "application", "    - name: greeter\n      ref: "+e.ref("libs/greeter")+"\n      version: ^2.0.0\n    - name: common\n      ref: "+e.ref("libs/common")+"\n      version: ~1.0.0\n")
	os.WriteFile(filepath.Join(app, "piri.yaml"), []byte(man), 0o644)
	if _, errOut, code := e.run("render", app); code == 0 || !strings.Contains(errOut, "lockfile out of date") {
		t.Fatalf("stale lock: code %d: %s", code, errOut)
	}
	e.run("deps", "update", app)

	// A digest that doesn't match is fatal, with no override.
	lf, _ = lock.Read(app)
	lf.Packages["common"].Digest = "sha256:" + strings.Repeat("0", 64)
	lf.Write(app)
	if _, errOut, code := e2.run("render", app); code == 0 || !strings.Contains(errOut, "not found") {
		t.Fatalf("bad digest: code %d: %s", code, errOut)
	}

	// pull --untar.
	dest := t.TempDir()
	out, errOut, code = e.run("pull", e.ref("libs/greeter"), "--version", "^2", "--untar", "-d", dest)
	if code != 0 {
		t.Fatalf("pull: %s", errOut)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "greeter", "piri.lock")); err != nil || !strings.Contains(string(b), "lockVersion: 1") {
		t.Fatalf("pulled lock: %v", err)
	}
	if _, errOut, code := e.run("pull", e.ref("libs/greeter:2.0.0"), "--untar", "-d", dest); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("pull over existing dir: %s", errOut)
	}
}
