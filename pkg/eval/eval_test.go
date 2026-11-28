package eval

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/pkgsrc"
)

const testManifestYAML = "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: t\n  version: 1.0.0\n"

func newEval(t *testing.T, files map[string]string) (*Evaluator, string) {
	t.Helper()
	dir := t.TempDir()
	files["piri.yaml"] = testManifestYAML
	for name, content := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pkg.Close() })
	prof, err := profile.New("1.34", nil)
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Options{Package: pkg, Profile: prof, MaxSteps: 100000})
	if err != nil {
		t.Fatal(err)
	}
	return e, dir
}

func loadErr(t *testing.T, e *Evaluator, file string) string {
	t.Helper()
	_, err := e.LoadModule(file)
	if err == nil {
		t.Fatalf("loading %s: expected an error", file)
	}
	return e.FormatError(err).Error()
}

// The universe is the sandbox boundary: adding names must be deliberate.
func TestUniverseIsPinned(t *testing.T) {
	e, _ := newEval(t, map[string]string{})
	want := []string{"base64", "duration", "hash", "json", "quantity", "semver", "struct", "warn", "yaml"}
	if got := e.Predeclared(); !reflect.DeepEqual(got, want) {
		t.Fatalf("universe = %v, want %v (update docs/11-security.md when changing this)", got, want)
	}
}

func TestDialect(t *testing.T) {
	for src, want := range map[string]string{
		"def f():\n    while True:\n        pass\n":                    "does not support while loops",
		"def f(n):\n    return f(n)\nx = f(1)\n":                       "called recursively",
		"x = 1\nx = 2\n":                                               "cannot reassign global x",
		"def f():\n    for i in range(10000000):\n        pass\nf()\n": "too many steps",
	} {
		e, _ := newEval(t, map[string]string{"m.star": src})
		if got := loadErr(t, e, "m.star"); !strings.Contains(got, want) {
			t.Errorf("%q: got %q, want %q", src, got, want)
		}
	}
	// Allowed: sets and top-level control flow.
	e, _ := newEval(t, map[string]string{"ok.star": "s = set([1, 1, 2])\nn = 0\nfor x in s:\n    pass\nif len(s) == 2:\n    y = 1\n"})
	if _, err := e.LoadModule("ok.star"); err != nil {
		t.Fatal(e.FormatError(err))
	}
}

func TestLoadResolution(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"rel.star":     `load("lib/x.star", "x")`,
		"escape.star":  `load("//../x.star", "x")`,
		"noext.star":   `load("//lib/x", "x")`,
		"dep.star":     `load("@redis//lib.star", "x")`,
		"crd.star":     `load("@crd//monitoring.coreos.com/v1", "x")`,
		"k8sbad.star":  `load("@k8s//apps/v2", "x")`,
		"stdbad.star":  `load("@std//lables", "x")`,
		"cycle_a.star": `load("//cycle_b.star", "b")` + "\na = 1\n",
		"cycle_b.star": `load("//cycle_a.star", "a")` + "\nb = 1\n",
		"schema.star":  `load("//lib/x.star", "x")`,
		"lib/x.star":   "x = 1\n",
		"good.star":    `load("//lib/x.star", "x")` + "\n" + `load("@std//names", "fullname")` + "\n" + `load("@k8s//apps/v1", "Deployment")` + "\ny = x\n",
	})
	for file, want := range map[string]string{
		"rel.star":     "relative labels are not allowed",
		"escape.star":  "escapes the package root",
		"noext.star":   "must end in .star",
		"dep.star":     "unknown repository @redis",
		"crd.star":     "no CRD in spec.crds.install or spec.crds.typesOnly",
		"k8sbad.star":  `unknown module @k8s//apps/v2 for Kubernetes 1.34.0`,
		"stdbad.star":  `unknown standard library module @std//lables`,
		"cycle_a.star": "load cycle: cycle_a.star -> cycle_b.star -> cycle_a.star",
		"schema.star":  "schema files may only load @std//schema, @k8s, @crd",
	} {
		if got := loadErr(t, e, file); !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want %q", file, got, want)
		}
	}
	if _, err := e.LoadModule("good.star"); err != nil {
		t.Fatal(e.FormatError(err))
	}
}

func TestFilesAreConfined(t *testing.T) {
	e, dir := newEval(t, map[string]string{
		"files/a.txt": "hello",
		"files/b.txt": "b",
		"secret.txt":  "nope",
		"read.star":   "def f(ctx, p):\n    return ctx.files.read(p)\n",
	})
	outside := filepath.Join(filepath.Dir(dir), "outside.txt")
	os.WriteFile(outside, []byte("outside"), 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, "files", "link.txt")); err != nil {
		t.Fatal(err)
	}
	g, err := e.LoadModule("read.star")
	if err != nil {
		t.Fatal(err)
	}
	ctx := e.NewCtx(starlark.None, Release{Name: "r", Namespace: "n"})
	call := func(p string) (starlark.Value, error) { return e.Call(g["f"], ctx, starlark.String(p)) }

	if v, err := call("files/a.txt"); err != nil || v != starlark.String("hello") {
		t.Errorf("read files/a.txt = %v, %v", v, err)
	}
	for _, p := range []string{"secret.txt", "files/../secret.txt", "../outside.txt", "/etc/passwd", "files/link.txt"} {
		if _, err := call(p); err == nil {
			t.Errorf("read %s: expected an error", p)
		}
	}
}

func TestCtxIsFrozen(t *testing.T) {
	e, _ := newEval(t, map[string]string{"m.star": "def f(ctx):\n    ctx.release.name = 'x'\n"})
	g, _ := e.LoadModule("m.star")
	ctx := e.NewCtx(starlark.None, Release{Name: "r"})
	if _, err := e.Call(g["f"], ctx); err == nil {
		t.Fatal("expected an error assigning to frozen ctx")
	}
}

func TestBuiltins(t *testing.T) {
	e, _ := newEval(t, map[string]string{"m.star": `
y = yaml.encode({"b": [1, "on"], "a": "x"})
d = yaml.decode("a: 1\nb: [x, 2.5]\n")
b = base64.decode(base64.encode("hi"))
h = hash.sha256("abc")
f = hash.fnv32("abc")
v = semver.parse("1.2.3-rc.1")
c = semver.compare("1.2.0", "1.10.0")
m = semver.matches("1.31.2", ">=1.29 <1.34")
s = duration.parse("1h30m")
`})
	g, err := e.LoadModule("m.star")
	if err != nil {
		t.Fatal(e.FormatError(err))
	}
	check := func(name, want string) {
		t.Helper()
		if got := g[name].String(); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	check("y", `"a: x\nb:\n  - 1\n  - \"on\"\n"`)
	check("d", `{"a": 1, "b": ["x", 2.5]}`)
	check("b", `"hi"`)
	check("h", `"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"`)
	check("f", `"1a47e90b"`)
	check("c", "-1")
	check("m", "True")
	check("s", "5400")
	if p, _ := g["v"].(starlark.HasAttrs).Attr("prerelease"); p.String() != `"rc.1"` {
		t.Errorf("prerelease = %s", p)
	}
}

func TestWarnAndPrint(t *testing.T) {
	var buf strings.Builder
	e, _ := newEval(t, map[string]string{"m.star": "warn('careful')\nprint('hello')\n"})
	e.Debug = &buf
	if _, err := e.LoadModule("m.star"); err != nil {
		t.Fatal(err)
	}
	if len(e.Warnings) != 1 || e.Warnings[0].Message != "careful" || e.Warnings[0].Location.String() != "m.star:1:5" {
		t.Errorf("warnings = %v", e.Warnings)
	}
	if !strings.Contains(buf.String(), "[t@1.0.0 m.star:2:6] hello") {
		t.Errorf("print output = %q", buf.String())
	}
}

func TestQuantityBuiltin(t *testing.T) {
	e, _ := newEval(t, map[string]string{"q.star": `
load("@k8s//core/v1", "Container")
a = quantity.parse("1.5Gi")
b = quantity.parse("512Mi")
total = str(a + b)
half = str(a / 2)
bigger = a > b
eq = quantity.parse("1Gi") == quantity.parse("1024Mi")
milli = quantity.parse("250m").milli_value
c = Container(name = "x", resources = {"limits": {"memory": a + b}})
stored = c.resources.limits["memory"]
`})
	g, err := e.LoadModule("q.star")
	if err != nil {
		t.Fatal(e.FormatError(err))
	}
	for name, want := range map[string]string{"total": `"2Gi"`, "half": `"768Mi"`, "bigger": "True", "eq": "True", "milli": "250", "stored": `"2Gi"`} {
		if got := g[name].String(); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
}
