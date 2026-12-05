package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/pkgsrc"
)

func run(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	code = Execute(args, &out, &errb)
	return out.String(), errb.String(), code
}

func TestInitLintRender(t *testing.T) {
	for _, kind := range []string{"app", "library"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "my-"+kind)
			args := []string{"init", dir}
			if kind == "library" {
				args = append(args, "--library")
			}
			if _, errOut, code := run(t, args...); code != 0 {
				t.Fatalf("init: %s", errOut)
			}
			out, _, code := run(t, "lint", dir)
			if code != 0 || !strings.Contains(out, "lint: 0 error(s), 0 warning(s)") {
				t.Fatalf("lint of fresh scaffold:\n%s", out)
			}
			if kind == "library" {
				return
			}
			if out, errOut, code := run(t, "test", dir); code != 0 || !strings.Contains(out, "test: 5 passed, 0 failed") {
				t.Fatalf("test of fresh scaffold:\n%s%s", out, errOut)
			}
			out, errOut, code := run(t, "render", dir, "--set", "replicas=3", "-o", "inventory")
			if code != 0 {
				t.Fatalf("render: %s", errOut)
			}
			if !strings.Contains(out, "apps/Deployment") || !strings.Contains(out, "default/my-app") {
				t.Errorf("inventory:\n%s", out)
			}
			if _, _, code := run(t, "fmt", "--check", dir); code != 0 {
				t.Errorf("scaffold is not formatted")
			}
		})
	}
}

func TestInitRefusesNonEmptyDir(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "x"), nil, 0o644)
	if _, errOut, code := run(t, "init", dir, "--name", "x"); code == 0 || !strings.Contains(errOut, "not empty") {
		t.Errorf("code=%d stderr=%s", code, errOut)
	}
}

func TestLintReportsErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "broken")
	run(t, "init", dir)
	os.WriteFile(filepath.Join(dir, "tests", "values", "bad.yaml"), []byte("replicaz: 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.star"), []byte("def main(ctx):\n  return []\n"), 0o644)
	out, _, code := run(t, "lint", dir)
	if code == 0 {
		t.Fatal("lint should fail")
	}
	for _, want := range []string{`tests/values/bad.yaml`, `unknown key ".replicaz"`, `hint: did you mean "replicas"?`, "main.star is not formatted"} {
		if !strings.Contains(out, want) {
			t.Errorf("lint output missing %q:\n%s", want, out)
		}
	}
}

func TestRenderOutputs(t *testing.T) {
	pkg := "../../examples/webapp"
	out, _, code := run(t, "render", pkg, "-o", "json", "--phase", "migrate")
	if code != 0 || !strings.Contains(out, `"name": "migrate"`) || strings.Contains(out, `"name": "main"`) {
		t.Errorf("json/phase output:\n%s", out)
	}
	dir := filepath.Join(t.TempDir(), "out")
	if _, errOut, code := run(t, "render", pkg, "-o", "dir="+dir); code != 0 {
		t.Fatal(errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "main", "00-serviceaccount-webapp.yaml")); err != nil {
		t.Error(err)
	}
	if _, errOut, code := run(t, "render", pkg, "-o", "dir="+dir); code == 0 || !strings.Contains(errOut, "not empty") {
		t.Errorf("rendering into a non-empty dir should fail: %s", errOut)
	}
	out, _, _ = run(t, "render", pkg, "--no-source-comments")
	if strings.Contains(out, "# Source:") {
		t.Error("source comments not removed")
	}
	if _, errOut, code := run(t, "render", pkg, "-o", "xml"); code == 0 || !strings.Contains(errOut, "unknown output format") {
		t.Errorf("bad -o: %s", errOut)
	}
}

func TestLintWarnsAboutMapOrder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ordered")
	run(t, "init", dir)
	os.WriteFile(filepath.Join(dir, "schema.star"), []byte(`load("@std//schema", "s")

schema = s.object(
    env = s.map(s.string(), default = {"B": "1", "A": "2"}),
)
`), 0o644)
	os.WriteFile(filepath.Join(dir, "main.star"), []byte(`def main(ctx):
    return [{
        "apiVersion": "v1",
        "kind": "ConfigMap",
        "metadata": {"name": "c"},
        "data": {"keys": ",".join([k for k in ctx.values.env])},
    }]
`), 0o644)
	out, _, _ := run(t, "render", dir)
	if !strings.Contains(out, "keys: B,A") {
		t.Errorf("values maps should keep source order:\n%s", out)
	}
	out, _, _ = run(t, "lint", dir)
	for _, want := range []string{"ConfigMap default/c.data.keys: output depends on the iteration order of a values map", "main.star:2:13"} {
		if !strings.Contains(out, want) {
			t.Errorf("lint output missing %q:\n%s", want, out)
		}
	}
}

func TestLintWarnsAboutAny(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "anyschema")
	run(t, "init", dir)
	src, _ := os.ReadFile(filepath.Join(dir, "schema.star"))
	os.WriteFile(filepath.Join(dir, "schema.star"), []byte(strings.Replace(string(src), "    port = ", "    extra = s.any(),\n    port = ", 1)), 0o644)
	out, _, _ := run(t, "lint", dir)
	if !strings.Contains(out, ".extra is s.any()") || strings.Count(out, "is s.any()") != 1 {
		t.Errorf("lint output:\n%s", out)
	}
}

func TestFmtManifest(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "piri.yaml")
	os.WriteFile(p, []byte("# top\nkind: Package\napiVersion: piri.dev/v1alpha1\nmetadata:\n    version: 1.0.0\n    name: x # n\nspec:\n    type: application\n"), 0o644)
	if out, _, code := run(t, "fmt", "--check", dir); code == 0 || !strings.Contains(out, "piri.yaml") {
		t.Fatalf("--check should report piri.yaml: %d %s", code, out)
	}
	run(t, "fmt", dir)
	got, _ := os.ReadFile(p)
	want := "# top\napiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: x # n\n  version: 1.0.0\nspec:\n  type: application\n"
	if string(got) != want {
		t.Errorf("formatted:\n%s\nwant:\n%s", got, want)
	}
}

func TestExampleTests(t *testing.T) {
	out, errOut, code := run(t, "test", "../../examples/webapp")
	if code != 0 || !strings.Contains(out, ", 0 failed") {
		t.Fatalf("piri test examples/webapp:\n%s%s", out, errOut)
	}
}

func TestPolicyExitCode(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte("apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: p\n  version: 1.0.0\nspec:\n  type: application\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.star"), []byte("def main(ctx):\n    return [{\"apiVersion\": \"v1\", \"kind\": \"ConfigMap\", \"metadata\": {\"name\": \"c\", \"namespace\": \"elsewhere\"}}]\n"), 0o644)
	_, errOut, code := run(t, "render", dir)
	if code != ExitPolicy || !strings.Contains(errOut, "error[policy]: PIRI007") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	// --policy lowers the rule to a warning.
	pol := filepath.Join(t.TempDir(), "policy.yaml")
	os.WriteFile(pol, []byte("apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI007: warn\n"), 0o644)
	out, errOut, code := run(t, "render", dir, "--policy", pol)
	if code != 0 || !strings.Contains(errOut, "warning[policy]: PIRI007") || !strings.Contains(out, "name: c") {
		t.Fatalf("--policy (exit %d):\n%s", code, errOut)
	}
	if out, _, code := run(t, "lint", dir, "--policy", pol); code != 0 || !strings.Contains(out, "warning[policy]: PIRI007") {
		t.Fatalf("lint --policy (exit %d):\n%s", code, out)
	}
	os.WriteFile(pol, []byte("apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI008: warn\n"), 0o644)
	if _, errOut, code := run(t, "render", dir, "--policy", pol); code != ExitError || !strings.Contains(errOut, `unknown rule "PIRI008"`) {
		t.Fatalf("bad policy file (exit %d):\n%s", code, errOut)
	}

	// Starlark policies, relative to the policy file; their violations
	// exit with the policy code too.
	os.MkdirAll(filepath.Join(filepath.Dir(pol), "policy"), 0o755)
	os.WriteFile(filepath.Join(filepath.Dir(pol), "policy", "org.star"), []byte("def check(obj, ctx):\n    if obj.kind == \"ConfigMap\" and not obj.data:\n        return [violation(\"ORG001\", \"error\", \"empty ConfigMap\")]\n    return []\n"), 0o644)
	os.WriteFile(pol, []byte("apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI007: off\nstarlark:\n  - file: policy/org.star\n"), 0o644)
	if _, errOut, code := run(t, "render", dir, "--policy", pol); code != ExitPolicy || !strings.Contains(errOut, "error[policy]: ORG001 ConfigMap elsewhere/c: empty ConfigMap") {
		t.Fatalf("starlark policy (exit %d):\n%s", code, errOut)
	}
}

func TestPackageReproducibleAndRenderable(t *testing.T) {
	src := filepath.Join("..", "..", "examples", "webapp")
	d1, d2 := t.TempDir(), t.TempDir()
	out1, errOut, code := run(t, "package", src, "-d", d1)
	if code != 0 {
		t.Fatalf("package: %s", errOut)
	}
	out2, _, _ := run(t, "package", src, "-d", d2)
	if strings.Split(out1, "\n")[1] != strings.Split(out2, "\n")[1] {
		t.Fatalf("digests differ:\n%s\n%s", out1, out2)
	}
	tgz := filepath.Join(d1, "webapp-0.1.0.piri.tgz")
	fromDir, _, _ := run(t, "render", src)
	fromTgz, errOut, code := run(t, "render", tgz)
	if code != 0 || fromDir != fromTgz {
		t.Fatalf("render of the archive differs (code %d): %s", code, errOut)
	}
}

// lint checks the types of every file, also those no render loads (a
// library's), and reports a static error once, not once per render.
func TestLintChecksTypes(t *testing.T) {
	lib := filepath.Join(t.TempDir(), "lib")
	run(t, "init", lib, "--library")
	os.WriteFile(filepath.Join(lib, "lib.star"), []byte("def hello(name: str) -> str:\n    return name\n\ndef bad() -> str:\n    return hello(1)\n"), 0o644)
	out, _, code := run(t, "lint", lib)
	if code == 0 || !strings.Contains(out, "error[types]: in call to 'hello()', parameter 'name' got value of type 'int', want 'str'") {
		t.Fatalf("library lint:\n%s", out)
	}

	app := filepath.Join(t.TempDir(), "app")
	run(t, "init", app)
	os.WriteFile(filepath.Join(app, "lib", "extra.star"), []byte("load(\"@k8s//core/v1\", \"ConfigMap\")\n\ndef cm() -> ConfigMap:\n    return ConfigMap(metdata = {})\n"), 0o644)
	os.WriteFile(filepath.Join(app, "main.star"), []byte("load(\"//lib/app.star\", \"deployment\")\nload(\"//lib/extra.star\", \"cm\")\n\ndef main(ctx: Ctx) -> list[Any]:\n    return [deployment(ctx), cm()]\n"), 0o644)
	out, _, code = run(t, "lint", app)
	if code == 0 || strings.Count(out, "got unexpected keyword argument: metdata") != 1 {
		t.Fatalf("app lint should report the error once:\n%s", out)
	}
}

// String literal type arguments, which buildtools doesn't parse, are
// formatted like the rest of the file and kept.
func TestFormatTypeStrings(t *testing.T) {
	src := "def f(v:Values['image.tag'],d: Deployment[\"spec.template\"]|None=None)->Values[\"x\"]:\n    y: list[Values['a[]']] = cast(Values[\"b\"], v)\n    return isinstance(y, Values[\"c\"])\n\nz = \"__piri_type_arg_0_\"\n\ntype S = struct[{'a': Values['a'], \"b\": int}]\n"
	want := "def f(v: Values[\"image.tag\"], d: Deployment[\"spec.template\"] | None = None) -> Values[\"x\"]:\n    y: list[Values[\"a[]\"]] = cast(Values[\"b\"], v)\n    return isinstance(y, Values[\"c\"])\n\nz = \"__piri_type_arg_0_\"\n\ntype S = struct[{\"a\": Values[\"a\"], \"b\": int}]\n"
	out, ok, err := Format("m.star", []byte(src))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if string(out) != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

// lint -o sarif reports the findings as SARIF 2.1.0, located in the
// package's files.
func TestLintSARIF(t *testing.T) {
	lib := filepath.Join(t.TempDir(), "lib")
	run(t, "init", lib, "--library")
	os.WriteFile(filepath.Join(lib, "lib.star"), []byte("def hello(name: str) -> str:\n    return name\n\ndef bad() -> str:\n    return hello(1)\n"), 0o644)
	os.Remove(filepath.Join(lib, "README.md"))
	out, _, code := run(t, "lint", "-o", "sarif", lib)
	if code == 0 {
		t.Fatalf("lint passed:\n%s", out)
	}
	var log struct {
		Version string
		Runs    []struct {
			Tool struct {
				Driver struct {
					Name  string
					Rules []struct{ ID string }
				}
			}
			OriginalURIBaseIDs map[string]struct{ URI string } `json:"originalUriBaseIds"`
			Results            []struct {
				RuleID    string
				Level     string
				Message   struct{ Text string }
				Locations []struct {
					PhysicalLocation struct {
						ArtifactLocation struct {
							URI       string
							URIBaseID string `json:"uriBaseId"`
						}
						Region *struct{ StartLine, StartColumn, EndColumn int }
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(out), &log); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 || log.Runs[0].Tool.Driver.Name != "piri" {
		t.Fatalf("log:\n%s", out)
	}
	r := log.Runs[0]
	if base := r.OriginalURIBaseIDs["PKGROOT"].URI; !strings.HasPrefix(base, "file:///") || !strings.HasSuffix(base, "/lib/") {
		t.Errorf("base = %q", base)
	}
	var sawType, sawReadme bool
	for _, res := range r.Results {
		switch {
		case res.RuleID == "types" && strings.Contains(res.Message.Text, "parameter 'name' got value of type 'int'"):
			sawType = true
			if res.Level != "error" || len(res.Locations) != 1 {
				t.Fatalf("type error: %+v", res)
			}
			pl := res.Locations[0].PhysicalLocation
			if pl.ArtifactLocation.URI != "lib.star" || pl.ArtifactLocation.URIBaseID != "PKGROOT" || pl.Region == nil || pl.Region.StartLine != 5 || pl.Region.StartColumn == 0 {
				t.Errorf("type error location: %+v", pl)
			}
		case strings.Contains(res.Message.Text, "README.md is missing"):
			sawReadme = true
			if res.Level != "warning" || res.RuleID != "lint" {
				t.Errorf("README warning: %+v", res)
			}
		}
	}
	if !sawType || !sawReadme {
		t.Errorf("results:\n%s", out)
	}
	var ids []string
	for _, rule := range r.Tool.Driver.Rules {
		ids = append(ids, rule.ID)
	}
	if !slices.Contains(ids, "types") || !slices.Contains(ids, "lint") {
		t.Errorf("rules = %v", ids)
	}
}

// piri project writes the project file and the generated files of a new
// package, which packaging leaves out.
func TestProject(t *testing.T) {
	app := filepath.Join(t.TempDir(), "app")
	run(t, "init", app)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	out, errOut, code := run(t, "project", app)
	if code != 0 {
		t.Fatalf("project: %s %s", out, errOut)
	}
	for _, f := range []string{"starlark-project.json", ".piri/types/env/root/package.stari", ".piri/schema/values.schema.json"} {
		if _, err := os.Stat(filepath.Join(app, f)); err != nil {
			t.Error(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(app, "starlark-project.json"))
	if !strings.Contains(string(data), `"--quiet"`) || !strings.Contains(string(data), `"schema.star"`) {
		t.Errorf("project file:\n%s", data)
	}
	pkg, err := pkgsrc.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	files, err := archive.Files(pkg)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f == "starlark-project.json" || strings.HasPrefix(f, ".piri/") {
			t.Errorf("packaged %s", f)
		}
	}
}
