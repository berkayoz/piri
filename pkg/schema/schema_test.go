package schema

import (
	"fmt"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/values"
)

func compile(t *testing.T, src string) (*Schema, error) {
	t.Helper()
	b, err := kubedata.Load("1.34")
	if err != nil {
		t.Fatal(err)
	}
	thread := &starlark.Thread{}
	g, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, "schema.star", src, Module(b, Hooks{}))
	if err != nil {
		return nil, err
	}
	return FromStarlark(g["schema"])
}

func apply(t *testing.T, sch *Schema, yaml string) *Result {
	t.Helper()
	v, err := values.Parse("v.yaml", []byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return Apply(sch, v)
}

const testSchema = `
schema = s.object(
    replicas = s.int(default = 1, minimum = 0, maximum = 10),
    name = s.string(optional = True, pattern = "^[a-z]+$"),
    required = s.string(),
    host = s.string(format = "hostname", optional = True),
    mode = s.enum("a", "b", default = "a"),
    tags = s.list(s.string(), default = [], unique = True, max_items = 3),
    env = s.map(s.string(), default = {}),
    nested = s.object(
        enabled = s.bool(default = False),
        doc = s.string(default = "field named like an option"),
    ),
    opt = s.object(optional = True, x = s.int(default = 1)),
    res = s.k8s("core/v1", "ResourceRequirements", default = {"limits": {"memory": "1Gi"}}),
    either = s.one_of(s.int(), s.string(), optional = True),
    free = s.object(additional = True),
    pw = s.string(optional = True, sensitive = True),
    old = s.string(optional = True, deprecated = "use name"),
)
`

func TestApplyDefaultsAndValidation(t *testing.T) {
	sch, err := compile(t, testSchema)
	if err != nil {
		t.Fatal(err)
	}
	res := apply(t, sch, "required: x\nfree: {anything: [1]}\npw: secret\nold: v\neither: two\n")
	if len(res.Errors) > 0 {
		t.Fatalf("errors: %v", res.Errors)
	}
	d := res.Data
	if d["replicas"] != int64(1) || d["mode"] != "a" || d["nested"].(map[string]any)["doc"] != "field named like an option" {
		t.Errorf("defaults = %v", d)
	}
	if _, ok := d["opt"]; ok {
		t.Errorf("optional object should be absent: %v", d["opt"])
	}
	if d["free"].(map[string]any)["anything"] == nil {
		t.Errorf("additional keys dropped")
	}
	if len(res.Sensitive) != 1 || res.Sensitive[0] != ".pw" {
		t.Errorf("sensitive = %v", res.Sensitive)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0].Error(), "deprecated: use name") {
		t.Errorf("warnings = %v", res.Warnings)
	}

	bad := apply(t, sch, strings.Join([]string{
		"replicas: 11", "name: ABC", "host: not_a_host", "mode: c", "tags: [a, a, b, c]",
		"nested: {enabld: true}", "res: {limits: {memory: huge}}", "either: [1]", "extra: 1", "",
	}, "\n"))
	var msgs []string
	for _, p := range bad.Errors {
		msgs = append(msgs, p.Error())
	}
	all := strings.Join(msgs, "\n")
	for _, want := range []string{
		".replicas: must be <= 10, got 11 (from v.yaml:1)",
		`.name: "ABC" does not match pattern`,
		`.host: "not_a_host" is not a valid hostname`,
		`.mode: "c" is not one of "a", "b"`,
		".tags: must have at most 3 items",
		".tags[1]: duplicate of item 0",
		`.nested.enabld: unknown key (did you mean "enabled"?) (from v.yaml:6)`,
		`.res.limits["memory"]: invalid quantity "huge"`,
		".either: value matches none of the allowed alternatives",
		".extra: unknown key",
		".required: required value is missing",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing error %q in:\n%s", want, all)
		}
	}
}

func TestDefinitionErrors(t *testing.T) {
	for src, want := range map[string]string{
		`schema = s.object(a = s.int(default = "x"))`:                "s.int: invalid default: want int, got string",
		`schema = s.object(a = s.int(default = 1, optional = True))`: "mutually exclusive",
		`schema = s.object(a = s.string(format = "phone"))`:          `unknown format "phone"`,
		`schema = s.object(a = s.int(bogus = 1))`:                    `unexpected keyword argument "bogus"`,
		`schema = s.object(a = s.k8s("core/v1", "Contaner"))`:        `has no type "Contaner" (did you mean "Container"?)`,
		`schema = s.object(a = s.dep("redis"))`:                      "not available here",
		`schema = s.object(a = s.crd("x.io/v1", "X"))`:               "not available here",
		`schema = s.string()`:                                        "top-level schema must be s.object",
		`schema = s.object(a = s.list(s.int(), default = [1, "x"]))`: "invalid default: [1]: want int",
	} {
		_, err := compile(t, src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n  got  %v\n  want %q", src, err, want)
		}
	}
}

func TestObjectDefault(t *testing.T) {
	sch, err := compile(t, `
schema = s.object(
    db = s.object(
        host = s.string(default = "localhost"),
        port = s.int(default = 5432),
        opts = s.map(s.string(), default = {}),
        default = {"host": "db.internal", "opts": {"z": "1", "a": "2"}},
    ),
)
`)
	if err != nil {
		t.Fatal(err)
	}
	for yaml, want := range map[string]map[string]any{
		"":                          {"host": "db.internal", "port": int64(5432), "opts": map[string]any{"z": "1", "a": "2"}},
		"db:\n  port: 1\n":          {"host": "db.internal", "port": int64(1), "opts": map[string]any{"z": "1", "a": "2"}},
		"db:\n  opts: {b: \"3\"}\n": {"host": "db.internal", "port": int64(5432), "opts": map[string]any{"z": "1", "a": "2", "b": "3"}},
	} {
		res := apply(t, sch, yaml)
		if len(res.Errors) > 0 {
			t.Fatalf("%q: %v", yaml, res.Errors)
		}
		if got := res.Data["db"]; !reflectEqual(got, want) {
			t.Errorf("%q: db = %#v", yaml, got)
		}
	}
	res := apply(t, sch, "")
	if got := values.OrderedKeys(res.Data["db"].(map[string]any)["opts"].(map[string]any), res.Order[".db.opts"]); strings.Join(got, ",") != "z,a" {
		t.Errorf("default map order = %v", got)
	}
	if _, err := compile(t, `schema = s.object(o = s.object(a = s.int(), default = {"a": "x"}))`); err == nil || !strings.Contains(err.Error(), "invalid default") {
		t.Errorf("bad object default: %v", err)
	}
}

func reflectEqual(a, b any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

func TestFrozenStruct(t *testing.T) {
	sch, err := compile(t, testSchema)
	if err != nil {
		t.Fatal(err)
	}
	res := apply(t, sch, "required: x\nenv: {B: '2', A: '1'}\n")
	v, err := Freeze(sch, res.Data, FreezeOptions{Order: res.Order})
	if err != nil {
		t.Fatal(err)
	}
	thread := &starlark.Thread{}
	g, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, "t.star", `
r = v.replicas
n = v.name
e = sorted(v.env.items())
g = v.get("name", "dflt")
d = v.nested.to_dict()
has = "replicas" in v
`, starlark.StringDict{"v": v})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"r": "1", "n": "None", "e": `[("A", "1"), ("B", "2")]`, "g": `"dflt"`,
		"d": `{"doc": "field named like an option", "enabled": False}`, "has": "True",
	} {
		if s := g[name].String(); s != want {
			t.Errorf("%s = %s, want %s", name, s, want)
		}
	}
	_, err = starlark.ExecFileOptions(&syntax.FileOptions{}, thread, "t.star", "x = v.replica\n", starlark.StringDict{"v": v})
	if err == nil || !strings.Contains(err.Error(), `values has no field "replica" (did you mean "replicas"?)`) {
		t.Errorf("unknown attr: %v", err)
	}
	_, err = starlark.ExecFileOptions(&syntax.FileOptions{}, thread, "t.star", "v.env['C'] = '3'\n", starlark.StringDict{"v": v})
	if err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Errorf("mutation: %v", err)
	}
}
