package eval

import (
	"errors"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/values"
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

// Typed objects and constructors have static types. Fields, constructor
// arguments and the elements added to list fields accept what they
// convert on assignment (dicts, sequences of dicts) and None (unset), but
// not other kinds of objects; an object type accepts only its objects.
func TestKubernetesTypes(t *testing.T) {
	ok := `load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "EnvVar", "EnvVarDict", "Service")

def container(name: str) -> Container:
    c = Container(name = name, image = "nginx")
    c.ports = [{"containerPort": 80}]
    c.resources = {"limits": {"cpu": quantity.parse("100m")}}
    c.resources.requests = {"memory": "64Mi"}
    c.env = []
    c.env.append(EnvVar(name = "A", value = "1"))
    c.env.insert(0, EnvVar(name = "B", value = "2"))
    c.env.extend([EnvVar(name = "C")])
    c.resources.limits["memory"] = "1Gi"
    c.command = ("a", "b")
    c.command = None
    c["image"] = None
    return c

def template(d: Deployment["spec.template"]) -> str | None:
    if d.metadata:
        return d.metadata.name
    return None

def deployment(name: str) -> Deployment:
    d = Deployment(metadata = {"name": name})
    d.spec = {"replicas": 1, "template": {"spec": {}}}
    d.spec.template.spec.containers = [container(name), {"name": "side"}]
    d.spec.template.spec.containers[0] = Container(name = "main")
    d.metadata.labels = {}
    for k in ["a", "b"]:
        d.metadata.labels[k] = k
    env: list[EnvVarDict] = [{"name": k, "value": "1"} for k in ["A", "B"]]
    d.spec.template.spec.containers[1].env = env
    r: int | None = None
    r = 2
    d.spec.replicas = r + 1
    template(d.spec.template)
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
		"def f(d: Deployment) -> Deployment:\n    return d\n\ny = f(Service())\n":      "parameter 'd' got value of type 'Service', want 'Deployment'",
		"y: Container = Container(name = \"a\")\ny.namee = \"b\"\n":                    "does not have field 'namee'\n --> m.star:5:3\n  |\n5 | y.namee = \"b\"\n  |   ^^^^^\n  = hint: did you mean \"name\"?",
		"z = Container(ports = [{\"containerPort\": 80}], image = 1)\n":                "parameter 'image' got value of type 'int', want 'str | None'",
		"def g(c: Container) -> int:\n    return c.name\n":                             "g() declares return type 'int' but may return 'str'",
		"def h(d: Deployment) -> None:\n    d[\"specc\"] = {}\n":                       `'d' of type 'Deployment' has no key "specc"`,
		"def g(c: Container) -> str:\n    return c.name\n\ny = g({\"name\": \"a\"})\n": "parameter 'c' got value of type 'dict[str, str]', want 'Container'",
		"def g(c: Container) -> None:\n    c.ports.append(80)\n":                       "parameter 'item' got value of type 'int', want 'ContainerPort'",
		"def g(c: Container) -> None:\n    c.ports.append({\"containerPort\": 80})\n":  "parameter 'item' got value of type 'dict[str, int]', want 'ContainerPort'",
		"def g(c: Container) -> None:\n    c.resources = Service()\n":                  "cannot assign type 'Service' to 'c.resources' of type 'ResourceRequirements | ResourceRequirementsDict | None'",
		"def g(c: Container) -> None:\n    c.ports[0] = 80\n":                          "cannot assign type 'int' to 'c.ports[0]' of type 'ContainerPort'",
		"def g(c: Container) -> None:\n    c.name = 1\n":                               "cannot assign type 'int' to 'c.name' of type 'str | None'",
		"def g(d: Deployment[\"spec.tmplate\"]) -> None:\n    pass\n":                  "error[types]: type 'DeploymentSpec' has no field \"tmplate\" in path \"spec.tmplate\"\n --> m.star:4:10\n  |\n4 | def g(d: Deployment[\"spec.tmplate\"]) -> None:\n  |          ^^^^^^^^^^\n  = hint: did you mean \"template\"?",
	} {
		e, _ := newEval(t, map[string]string{"m.star": "load(\"@k8s//apps/v1\", \"Deployment\")\nload(\"@k8s//core/v1\", \"Container\", \"Service\")\n\n" + src})
		got := loadErr(t, e, "m.star")
		if !strings.Contains(got, want) {
			t.Errorf("%s:\ngot:\n%s\nwant %q", src, got, want)
		}
		if n := strings.Count(got, "error["); n != 1 {
			t.Errorf("%s: %d errors, want 1:\n%s", src, n, got)
		}
	}
}

// Ctx and Values are the types of a package's ctx and values; @std files
// see the general Ctx, to which every package's Ctx is assignable.
func TestCtxAndValuesTypes(t *testing.T) {
	files := map[string]string{
		"schema.star": `load("@std//schema", "s")

schema = s.object(
    replicas = s.int(default = 1),
    suffix = s.string(optional = True),
    image = s.object(repo = s.string(default = "nginx")),
)
`,
		"lib.star": `load("@std//names", "fullname")

def name(ctx: Ctx) -> str:
    v: Values = ctx.values
    n: int = v.replicas
    return fullname(ctx, suffix = v.image.repo) + str(n)

def suffix(ctx: Ctx) -> str | None:
    return ctx.values.suffix
`,
	}
	e, _ := newEval(t, files)
	g, err := e.LoadModule("lib.star")
	if err != nil {
		t.Fatal(e.FormatError(err))
	}
	sch, _, err := e.Schema(e.Root())
	if err != nil {
		t.Fatal(err)
	}
	vals, err := schemaValues(sch, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := e.NewCtx(vals, Release{Name: "r", Namespace: "n"})
	v, err := e.Call(g["name"], ctx)
	if err != nil {
		t.Fatal(e.FormatError(err))
	}
	if v.String() != `"r-t-nginx1"` {
		t.Errorf("name(ctx) = %s", v)
	}

	for src, want := range map[string]string{
		"def f(ctx: Ctx) -> str:\n    return ctx.values.suffix\n":                                                                             "f() declares return type 'str' but may return 'str | None'",
		"def f(ctx: Ctx) -> int:\n    return ctx.values.replcas\n":                                                                            "'ctx.values' of type 'Values' does not have field 'replcas'",
		"def f(ctx: Ctx) -> str:\n    return ctx.relase.name\n":                                                                               "'ctx' of type 'Ctx' does not have field 'relase'",
		"def f(v: Values) -> str:\n    return v.image.tag\n":                                                                                  "'v.image' of type 'ValuesImage' does not have field 'tag'",
		"def f(i: Values[\"image\"]) -> str:\n    return i.repo\n\ndef g(ctx: Ctx) -> str:\n    return f(ctx.values.image) + f(ctx.values)\n": "parameter 'i' got value of type 'Values', want 'ValuesImage'",
		"def f(r: Values[\"image.repo\"]) -> int:\n    return r\n":                                                                            "f() declares return type 'int' but may return 'str'",
		"def f(i: Values[\"imag\"]) -> None:\n    pass\n":                                                                                     "type 'Values' has no field \"imag\" in path \"imag\"\n --> m.star:1:10\n  |\n1 | def f(i: Values[\"imag\"]) -> None:\n  |          ^^^^^^\n  = hint: did you mean \"image\"?",
		"def f(ctx: Ctx) -> bool:\n    return ctx.kube.has(1)\n":                                                                              "parameter 'api' got value of type 'int', want 'str'",
		"x = semver.parse(\"1.2.3\").majr\n":                                                                                                  "does not have field 'majr'",
		"x = struct(a = 1)\n\ny: struct[{\"a\": str}] = x\n":                                                                                  "cannot assign type 'struct[{\"a\": int}]' to 'y' of type 'struct[{\"a\": str}]'",
		"x = struct(a = 1)\n\ny: struct[{\"a\": int}] = x\n":                                                                                  "",
		"q = quantity.parse(\"1Gi\")\n\nx: Quantity = -(2 * q + q / 2 - q * 1.5)\n\ny: bool = q < q\n":                                        "",
		"def f(q: Quantity) -> Quantity:\n    return q + 1\n":                                                                                 "operator '+' cannot be applied to types 'Quantity' and 'int'",
		"def f(q: Quantity) -> Quantity:\n    return 2 / q\n":                                                                                 "operator '/' cannot be applied to types 'int' and 'Quantity'",
	} {
		files["m.star"] = src
		e, _ := newEval(t, files)
		_, err := e.LoadModule("m.star")
		if want == "" {
			if err != nil {
				t.Errorf("%s: %v", src, e.FormatError(err))
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: no error, want %q", src, want)
		} else if got := e.FormatError(err).Error(); !strings.Contains(got, want) {
			t.Errorf("%s:\ngot:\n%s\nwant %q", src, got, want)
		}
	}
}

// The ctx of transforms and policies has its own type, with the root
// package's values.
func TestExternalCtxType(t *testing.T) {
	e, _ := newEval(t, map[string]string{
		"schema.star": "load(\"@std//schema\", \"s\")\n\nschema = s.object(replicas = s.int(default = 1))\n",
	})
	files := Sources{"t.star": "def transform(ctx: Ctx, objs: list[Any]) -> list[Any]:\n    n: int = ctx.values.replicas\n    return objs + [ctx.package]\n"}
	s, err := e.AddExternal("transform.0", "transforms/t.star", files, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.LoadExternal(s)
	if err == nil || !strings.Contains(e.FormatError(err).Error(), "'ctx' of type 'Ctx' does not have field 'package'") {
		t.Fatalf("got %v", err)
	}
}

// schemaValues applies and freezes values, as a render does.
func schemaValues(sch *schema.Schema, data map[string]any) (starlark.Value, error) {
	v := values.New()
	v.Data = data
	applied := schema.Apply(sch, v)
	if len(applied.Errors) > 0 {
		return nil, applied.Errors[0]
	}
	return schema.Freeze(sch, applied.Data, schema.FreezeOptions{Order: applied.Order})
}

// validate(v: Values) in the schema file is checked with the values type
// that the file's schema defines, once the schema is known.
func TestValidateIsChecked(t *testing.T) {
	sch := "load(\"@std//schema\", \"s\")\n\nschema = s.object(replicas = s.int(default = 1))\n\n"
	e, _ := newEval(t, map[string]string{"schema.star": sch + "def validate(v: Values) -> list[Any]:\n    n: int = v.replicas\n    return []\n"})
	if _, _, err := e.Schema(e.Root()); err != nil {
		t.Fatal(err)
	}
	e, _ = newEval(t, map[string]string{"schema.star": sch + "def validate(v: Values) -> list[Any]:\n    return [v.replcas]\n"})
	_, _, err := e.Schema(e.Root())
	if err == nil || !strings.Contains(err.Error(), "'v' of type 'Values' does not have field 'replcas'") {
		t.Fatalf("got %v", err)
	}
}

// Analyze types the expressions of unannotated code (inference mode),
// tolerates undefined names, and reports the errors piri reports.
func TestAnalyze(t *testing.T) {
	files := map[string]string{
		"schema.star": "load(\"@std//schema\", \"s\")\n\nschema = s.object(replicas = s.int(default = 1))\n",
	}
	e, _ := newEval(t, files)
	src := "load(\"@k8s//core/v1\", \"Container\")\n\ndef main(ctx):\n    v = ctx.values\n    c = Container(name = \"a\")\n    return [v.replicas, c.image, undefined_yet]\n\nx: int = \"s\"\n"
	f, err := FileOptions.Parse("main.star", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	a := e.Analyze(e.Root(), "main.star", []byte(src), []byte(src))
	if len(a.Errors) != 1 || !strings.Contains(a.Errors[0].Error(), "undefined: undefined_yet") {
		t.Errorf("errors = %v", a.Errors)
	}
	ret := f.Stmts[1].(*syntax.DefStmt).Body[2].(*syntax.ReturnStmt).Result.(*syntax.ListExpr)
	for i, want := range []string{"int", "str"} {
		if got := a.Type(ret.List[i]); got == nil || got.String() != want {
			t.Errorf("type of %d = %v, want %s", i, got, want)
		}
	}
	if got := a.Type(ret.List[2]); got != nil {
		t.Errorf("undefined name has type %v", got)
	}
}
