package testing

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	gotesting "testing"
)

func writePkg(t *gotesting.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if _, ok := files["piri.yaml"]; !ok {
		files["piri.yaml"] = "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: p\n  version: 1.0.0\n  description: x\nspec:\n  type: application\n  appVersion: \"2.0\"\n  kube:\n    versions: \">=1.34.0 <1.36.0\"\n"
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const mainStar = `load("@k8s//core/v1", "ConfigMap")
def main(ctx):
    data = {"n": str(ctx.values.n)}
    if ctx.values.versioned:
        data["minor"] = str(ctx.kube.version.minor)
    return [ConfigMap(metadata = {"name": ctx.release.name}, data = data)]
`

const schemaStar = `load("@std//schema", "s")
schema = s.object(n = s.int(default = 1, maximum = 5), versioned = s.bool(default = False))
`

func run(t *gotesting.T, dir string, opts Options) (*Summary, string) {
	t.Helper()
	var out bytes.Buffer
	opts.Dir, opts.Out = dir, &out
	sum, err := Run(opts)
	if err != nil {
		t.Fatal(err)
	}
	return sum, out.String()
}

func TestRunner(t *gotesting.T) {
	dir := writePkg(t, map[string]string{
		"main.star":               mainStar,
		"schema.star":             schemaStar,
		"lib/util.star":           "def double(x):\n    return 2 * x\n",
		"tests/values/one.yaml":   "n: 1\n",
		"tests/values/bad.yaml":   "# piri:test expect-error=\"must be <= 5\"\nn: 9\n",
		"tests/values/minor.yaml": "# piri:test kube=1.35 release=r\nversioned: true\n",
		"tests/main_test.star": `load("//lib/util.star", "double")
def test_double(t):
    t.eq(double(2), 4)

def test_render(t):
    res = t.render(values = {"n": 3}, name = "x")
    t.eq(res.find(kind = "ConfigMap").data["n"], "3")
    t.contains([o.metadata.name for o in res.objects()], "x")
    t.snapshot("three", res)

def test_fails(t):
    t.fails(lambda: t.render(values = {"n": 7}), "must be <= 5")
    t.fails(lambda: fail("boom"), "boom")

def test_package(t):
    t.eq(t.package.app_version, "2.0")
    t.ne(t.package.name, "q")
    t.true(len(t.policy(t.render())) > 0)  # PIRI rules don't apply to ConfigMaps: none expected
`,
	})
	sum, out := run(t, dir, Options{})
	// Snapshots don't exist yet; test_package's last assertion is wrong.
	if sum.Failed != 4 || !strings.Contains(out, "snapshot tests/snapshots/one.yaml does not exist") ||
		!strings.Contains(out, "FAIL main_test.star:test_package") || !strings.Contains(out, "t.true: False is not true") {
		t.Fatalf("first run:\n%s", out)
	}
	os.WriteFile(filepath.Join(dir, "tests/main_test.star"), []byte(strings.Replace(string(mustRead(t, dir, "tests/main_test.star")), "t.true(len(t.policy(t.render())) > 0)", "t.eq(t.policy(t.render()), [])", 1)), 0o644)
	sum, out = run(t, dir, Options{Update: true})
	if sum.Failed != 0 || len(sum.Updated) != 3 {
		t.Fatalf("update run (%d updated):\n%s", len(sum.Updated), out)
	}
	if got := string(mustRead(t, dir, "tests/snapshots/minor.yaml")); !strings.Contains(got, `minor: "35"`) || !strings.Contains(got, "name: r\n") {
		t.Errorf("pinned case snapshot:\n%s", got)
	}
	sum, out = run(t, dir, Options{})
	if sum.Failed != 0 || sum.Passed != 7 || !strings.Contains(out, "PASS values/one (Kubernetes 1.34, 1.35)") {
		t.Fatalf("clean run:\n%s", out)
	}

	// A snapshot difference fails with a diff.
	os.WriteFile(filepath.Join(dir, "tests/values/one.yaml"), []byte("n: 2\n"), 0o644)
	sum, out = run(t, dir, Options{Run: regexp.MustCompile("^values/one$")})
	if sum.Failed != 1 || sum.Passed != 0 || !strings.Contains(out, "-  n: \"1\"\n") || !strings.Contains(out, "+  n: \"2\"\n") {
		t.Fatalf("diff run:\n%s", out)
	}

	// Output that differs between versions needs a pin.
	os.WriteFile(filepath.Join(dir, "tests/values/one.yaml"), []byte("versioned: true\n"), 0o644)
	_, out = run(t, dir, Options{Run: regexp.MustCompile("^values/one$")})
	if !strings.Contains(out, "differs between Kubernetes 1.34 and Kubernetes 1.35") || !strings.Contains(out, "piri:test kube=") {
		t.Fatalf("version difference:\n%s", out)
	}

	// Stale snapshots are reported, and removed by --update-snapshots.
	os.Remove(filepath.Join(dir, "tests/values/one.yaml"))
	sum, out = run(t, dir, Options{})
	if sum.Failed != 1 || !strings.Contains(out, "tests/snapshots/one.yaml has no case") {
		t.Fatalf("stale run:\n%s", out)
	}
	sum, _ = run(t, dir, Options{Update: true})
	if sum.Failed != 0 || len(sum.Updated) != 1 {
		t.Fatalf("stale removal: %+v", sum)
	}
}

func TestRenderTransforms(t *gotesting.T) {
	dir := writePkg(t, map[string]string{
		"main.star":   mainStar,
		"schema.star": schemaStar,
		"transforms/add.star": `load("//helper.star", "suffix")
def transform(objs, ctx, args):
    for o in objs:
        o.data["added"] = args.value + suffix()
    return objs
`,
		"transforms/helper.star": "def suffix():\n    return \"!\"\n",
		"tests/main_test.star": `def test_transforms(t):
    res = t.render(transforms = [
        {"labels": {"team": "a"}, "target": {}},
        {"patch": {"target": {"kind": "ConfigMap"}, "merge": {"data": {"patched": "yes"}}}},
        {"starlark": {"file": "transforms/add.star", "args": {"value": "v"}}},
    ])
    cm = res.find(kind = "ConfigMap")
    t.eq(cm.metadata.labels["team"], "a")
    t.eq(cm.data["patched"], "yes")
    t.eq(cm.data["added"], "v!")

def test_no_match(t):
    t.fails(lambda: t.render(transforms = [{"drop": {"target": {"kind": "Secret"}}}]), "matches no objects")
    t.eq(len(t.render(transforms = [{"drop": {"target": {"kind": "Secret"}}, "optional": True}]).objects()), 1)

def test_outside_package(t):
    t.fails(lambda: t.render(transforms = [{"starlark": {"file": "../x.star"}}]), "escapes the package root")
`,
	})
	sum, out := run(t, dir, Options{})
	if sum.Failed != 0 || sum.Passed == 0 {
		t.Fatalf("transforms:\n%s", out)
	}
}

func mustRead(t *gotesting.T, dir, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
