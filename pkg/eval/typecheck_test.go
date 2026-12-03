package eval

import (
	"errors"
	"strings"
	"testing"

	"piri.dev/piri/pkg/diag"
)

// Type annotations are checked before a file runs, and the errors are
// "types" diagnostics at the offending expression.
func TestStaticTypeErrors(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"m.star": "def f(x: int) -> str:\n    return str(x)\n\ndef g():\n    return f(\"1\")\n",
	})
	_, err := e.LoadModule("m.star")
	var l diag.List
	if !errors.As(e.FormatError(err), &l) || len(l) != 1 {
		t.Fatalf("want one diagnostic, got %v", err)
	}
	d := l[0]
	if d.Stage != "types" || !strings.Contains(d.Message, "parameter 'x' got value of type 'str', want 'int'") {
		t.Errorf("diagnostic = %+v", d)
	}
	if d.Location.File != "m.star" || d.Location.Line != 5 || d.Location.Col != 14 || d.Excerpt != `    return f("1")` {
		t.Errorf("location = %+v, excerpt %q", d.Location, d.Excerpt)
	}
	// g never runs: the error is static.
}

// Calls in unannotated code are checked against typed callees.
func TestUntypedCallsAreChecked(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"lib.star": "def f(x: int) -> int:\n    return x\n",
		"m.star":   "load(\"//lib.star\", \"f\")\n\ndef main(ctx):\n    if False:\n        f(y = 1)\n    return []\n",
	})
	got := loadErr(t, e, "m.star")
	if !strings.Contains(got, "error[types]: 'f()' got unexpected keyword argument: y") || !strings.Contains(got, "m.star:5:") {
		t.Errorf("got:\n%s", got)
	}
}

// Loaded functions keep their declared types, and annotations are
// checked at run time too.
func TestLoadedTypesAndDynamicChecks(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"lib.star": "def twice(x: int) -> int:\n    return 2 * x\n",
		"ok.star":  "load(\"//lib.star\", \"twice\")\n\ny: int = twice(2)\n",
		"dyn.star": "load(\"//lib.star\", \"twice\")\n\ndef h(v):\n    return twice(v)\n\nz = h(\"x\")\n",
	})
	g, err := e.LoadModule("ok.star")
	if err != nil {
		t.Fatal(e.FormatError(err))
	}
	if g["y"].String() != "4" {
		t.Errorf("y = %s", g["y"])
	}
	if got := loadErr(t, e, "dyn.star"); !strings.Contains(got, "in call to twice(), parameter 'x' got value of type 'str', want 'int'") {
		t.Errorf("got:\n%s", got)
	}
}

// A dict in a type expression is not a value: it isn't rewritten into a
// position-recording call (dictpos.go), so it still denotes a type.
func TestDictInTypeIsNotRewritten(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"m.star": "type Named = dict[str, str]\n\ndef f(x: Named) -> Named:\n    return x\n\ny = f({\"name\": \"a\"})\nz: Mapping[str, str] = {\"name\": \"b\"}\n",
	})
	if _, err := e.LoadModule("m.star"); err != nil {
		t.Fatal(e.FormatError(err))
	}
	// The rewrite still applies to values, and their types still check.
	e, _ = newEval(t, map[string]string{"bad.star": "x: dict[str, int] = {\"name\": \"a\"}\n"})
	if got := loadErr(t, e, "bad.star"); !strings.Contains(got, "cannot assign type 'dict[str, str]' to 'x' of type 'dict[str, int]'") {
		t.Errorf("got:\n%s", got)
	}
}

// When a load fails, the error is reported at the load statement as
// without types, not as type errors about the missing symbols.
func TestFailedLoadReportsTheLoad(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"m.star": "load(\"//missing.star\", \"T\")\n\ndef f(x: T) -> T:\n    return x\n",
	})
	got := loadErr(t, e, "m.star")
	if !strings.Contains(got, "missing.star") || strings.Contains(got, "[types]") {
		t.Errorf("got:\n%s", got)
	}
}

// Typed objects and constructors have static types. Objects accept what
// they convert on assignment (dicts, sequences of dicts), but not other
// kinds of objects.
func TestKubernetesTypes(t *testing.T) {
	ok := `load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "Service")

def container(name: str) -> Container:
    c = Container(name = name, image = "nginx")
    c.ports = [{"containerPort": 80}]
    c.resources = {"limits": {"cpu": quantity.parse("100m")}}
    c.resources.requests = {"memory": "64Mi"}
    c.env = []
    c.env.append({"name": "A", "value": "1"})
    return c

def deployment(name: str) -> Deployment:
    d = Deployment(metadata = {"name": name})
    d.spec = {"replicas": 1, "template": {"spec": {}}}
    d.spec.template.spec.containers = [container(name), {"name": "side"}]
    n: int = d.spec.replicas
    s: str = d["metadata"]["name"]
    if "spec" in d:
        pass
    return d

x = deployment("web")
`
	e, _ := newEval(t, map[string]string{"ok.star": ok})
	if _, err := e.LoadModule("ok.star"); err != nil {
		t.Fatal(e.FormatError(err))
	}
	for src, want := range map[string]string{
		"def f(d: Deployment) -> Deployment:\n    return d\n\ny = f(Service())\n": "parameter 'd' got value of type 'Service', want 'Deployment'",
		"y: Container = Container(name = \"a\")\ny.namee = \"b\"\n":               "does not have field 'namee'",
		"z = Container(ports = [{\"containerPort\": 80}], image = 1)\n":           "parameter 'image' got value of type 'int', want 'str | None'",
		"def g(c: Container) -> int:\n    return c.name\n":                        "g() declares return type 'int' but may return 'str'",
		"def h(d: Deployment) -> None:\n    d[\"specc\"] = {}\n":                  `'d' of type 'Deployment' has no key "specc"`,
	} {
		e, _ := newEval(t, map[string]string{"m.star": "load(\"@k8s//apps/v1\", \"Deployment\")\nload(\"@k8s//core/v1\", \"Container\", \"Service\")\n\n" + src})
		if got := loadErr(t, e, "m.star"); !strings.Contains(got, want) {
			t.Errorf("%s:\ngot:\n%s\nwant %q", src, got, want)
		}
	}
}
