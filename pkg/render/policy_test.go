package render

import (
	"encoding/json"
	"strings"
	"testing"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/policy"
)

func TestStarlarkPolicy(t *testing.T) {
	cfg, err := policy.FromSpec([]byte("rules: {ORG002: error}\nstarlark:\n  - file: policy/org.star\n"), "testdata")
	if err != nil {
		t.Fatal(err)
	}
	// Stored in a revision and read back without the files.
	b, _ := json.Marshal(cfg)
	if cfg, err = policy.FromSpec(b, "/nonexistent"); err != nil {
		t.Fatal(err)
	}

	_, err = Render(Request{Package: examplePkg, Namespace: "prod", Policy: cfg})
	var l diag.List
	for _, d := range diag.Wrap("", err) {
		l = append(l, d)
	}
	if len(l) != 3 {
		t.Fatalf("want 3 errors (2 Services, 1 Deployment), got %v", err)
	}
	text := err.Error()
	for _, want := range []string{
		"error[policy]: ORG001 Service prod/webapp: Services need a team label",
		"error[policy]: ORG002 apps/Deployment prod/webapp: fewer than 3 replicas in prod", // raised to error
	} {
		if !strings.Contains(text, want) {
			t.Errorf("errors lack %q:\n%s", want, text)
		}
	}

	// Levels: off silences a rule; warnings don't fail the render.
	cfg.Rules = map[string]policy.Level{"ORG001": policy.Off}
	res, err := Render(Request{Package: examplePkg, Policy: cfg})
	if err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Rule, "PIRI") {
			rules = append(rules, v.Rule+":"+string(v.Level))
		}
	}
	if strings.Join(rules, ",") != "ORG002:warn" {
		t.Errorf("custom violations: %v", rules)
	}

	// The PIRI prefix is reserved.
	bad, err := policy.FromSpec(map[string]any{"starlark": []any{map[string]any{"file": "policy/bad.star"}}}, "testdata")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Render(Request{Package: examplePkg, Policy: bad}); err == nil || !strings.Contains(err.Error(), "reserved for built-in rules") {
		t.Errorf("got %v", err)
	}
}

func TestPolicyConfigErrors(t *testing.T) {
	for src, want := range map[string]string{
		"rules: {ORG001: warn}": `unknown rule "ORG001"`, // no Starlark policy could report it
		"rules: {PIRI999: warn}\nstarlark: [{file: policy/org.star}]": `unknown rule "PIRI999"`,
		"starlark: [{file: policy/missing.star}]":                     "missing.star",
		"starlark: [{file: policy/org.star, x: 1}]":                   "unknown field",
	} {
		if _, err := policy.FromSpec([]byte(src), "testdata"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", src, err, want)
		}
	}
}

// Findings about a container point at the container when it was built on
// its own (a Container(...) or a dict literal with a "name" key), with a
// note naming the object.
func TestPolicyLocatesParts(t *testing.T) {
	dir := pkg(t, map[string]string{
		"main.star": `load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container")
load("//lib.star", "sidecar")

def main(ctx):
    web = Container(name = "web", image = "web:1")
    return [Deployment(
        metadata = {"name": "a"},
        spec = {
            "selector": {"matchLabels": {"app": "a"}},
            "template": {
                "metadata": {"labels": {"app": "a"}},
                "spec": {"containers": [web, sidecar()]},
            },
        },
    )]
`,
		"lib.star": `def sidecar():
    return {"name": "proxy", "image": "proxy:1"}
`,
	})
	res, err := Render(Request{Package: dir})
	if err != nil {
		t.Fatal(err)
	}
	_, ds, err := res.Policy(nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range ds {
		if !strings.Contains(d.Message, "PIRI002") {
			continue
		}
		got[d.Location.String()] = strings.Join(d.Notes, "; ")
	}
	want := map[string]string{
		"main.star:6:20": "in the Deployment built at main.star:7:23",
		"lib.star:2:12":  "in the Deployment built at main.star:7:23",
	}
	if len(got) != len(want) {
		t.Fatalf("PIRI002 at %v, want %v", got, want)
	}
	for loc, note := range want {
		if got[loc] != note {
			t.Errorf("at %s: notes %q, want %q (all: %v)", loc, got[loc], note, got)
		}
	}
}
