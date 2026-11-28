package render

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"piri.dev/piri/pkg/transform"
)

const transformsYAML = `
- patch:
    target: {kind: Deployment, name: webapp}
    merge:
      spec:
        template:
          spec:
            nodeSelector: {pool: web}
            containers:
              - name: web
                env:
                  - {name: EXTRA, value: "1"}
- patch:
    target: {kind: Service, namespace: prod, labelSelector: "app.kubernetes.io/component in (web)"}
    json:
      - {op: add, path: /metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-internal, value: "true"}
- labels: {team: payments}
  annotations: {owner: payments@example.com}
  target: {}
- drop:
    target: {kind: Config*, name: "*-redis-config"}
- drop:
    target: {kind: PodDisruptionBudget}
  optional: true
- starlark:
    file: transforms/sidecar.star
    args: {image: "ghcr.io/acme/log-shipper:2.1"}
`

func loadTransforms(t *testing.T, src string) []transform.Transform {
	t.Helper()
	ts, err := transform.Load([]byte(src), "testdata")
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestTransforms(t *testing.T) {
	ts := loadTransforms(t, transformsYAML)
	// Embedded sources survive a JSON round trip (release revisions).
	b, err := json.Marshal(ts)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := transform.Load(b, "/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if got := ts[5].Starlark.Sources.Files(); strings.Join(got, ",") != "lib/names.star,sidecar.star" {
		t.Fatalf("embedded files: %v", got)
	}

	base := Request{Package: examplePkg, Namespace: "prod"}
	plain, err := Render(base)
	if err != nil {
		t.Fatal(err)
	}
	req := base
	req.Transforms = stored
	res, err := Render(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.InputDigest == plain.InputDigest {
		t.Error("transforms don't change the input digest")
	}
	inv, _ := res.Inventory(OutputOptions{})
	if strings.Contains(inv, "webapp-redis-config") {
		t.Errorf("drop didn't remove the ConfigMap:\n%s", inv)
	}
	if !strings.Contains(inv, "main         ConfigMap                                prod/webapp-shipper") {
		t.Errorf("new object missing or not in main:\n%s", inv)
	}
	out, err := res.YAML(OutputOptions{SourceComments: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"pool: web",
		"name: EXTRA",
		"image: ghcr.io/example/webapp:2.3.1", // strategic merge kept the web container
		"name: log-shipper",
		"service.beta.kubernetes.io/aws-load-balancer-internal: \"true\"",
		"team: payments",
		"owner: payments@example.com",
		"replicas: \"2\"",
		"# Source: transform transforms/sidecar.star:10:", // new objects point at the transform
		"# Source: webapp@0.1.0 lib/web.star",             // transformed objects keep their origin
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	// Only the web Service got the JSON patch.
	if n := strings.Count(out, "aws-load-balancer-internal"); n != 1 {
		t.Errorf("JSON patch applied %d times, want 1", n)
	}
}

func TestTransformErrors(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"no match":  {"- patch: {target: {kind: Ingress}, merge: {spec: {}}}", "transforms[0] (patch {kind=Ingress}): target {kind=Ingress} matches no objects"},
		"namespace": {"- drop: {target: {kind: Service, namespace: other}}", "matches no objects"},
		"bad field": {"- starlark: {file: transforms/bad.star}", "replicaz"},
		"json test": {"- patch: {target: {kind: Deployment}, json: [{op: test, path: /spec/replicas, value: 5}]}", "apps/Deployment webapp: testing value"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Render(Request{Package: examplePkg, Transforms: loadTransforms(t, tc.yaml)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if testing.Verbose() {
				t.Log(err)
			}
		})
	}
}

func TestTransformLoadErrors(t *testing.T) {
	for src, want := range map[string]string{
		"- {labels: {a: b}, drop: {target: {}}}":                        "exactly one",
		"- {patch: {target: {}}}":                                       "exactly one of merge and json",
		"- {patch: {target: {}, json: [{op: bogus, path: /a}]}}":        "patch.json",
		"- {drop: {target: {labelSelector: 'a in'}}}":                   "labelSelector",
		"- {starlark: {file: transforms/missing.star}}":                 "missing.star",
		"- {starlark: {file: transforms/sidecar.star}, foo: 1}":         "unknown field",
		"- {drop: {target: {kind: Job}}, target: {kind: Job}}":          "target belongs inside",
		"- {starlark: {file: ../escape.star, sources: {}}}":             "escape.star",
		"- {patch: {target: {name: '['}, merge: {a: 1}}}":               "invalid glob",
		"- {starlark: {file: transforms/sidecar.star}, optional: true}": "optional applies",
	} {
		_, err := transform.Load([]byte(src), "testdata")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", src, err, want)
		}
	}
}

// TestTransformSourcePaths: source selects a dependency by alias path,
// with everything below it, in a tree where two dependencies share the
// alias of their own dependency (app -> redis -> common, app -> postgres
// -> common). The piri.dev/source annotation stays <alias>@<version>.
func TestTransformSourcePaths(t *testing.T) {
	cm := func(name string) string {
		return `load("@k8s//core/v1", "ConfigMap")
def main(ctx):
    objs = [ConfigMap(metadata = {"name": "` + name + `"})]
    for alias in ["redis", "postgres", "common"]:
        if hasattr(ctx.deps, alias):
            objs.append(getattr(ctx.deps, alias).render(values = {}))
    return objs
`
	}
	deps := func(names ...string) string {
		if len(names) == 0 {
			return ""
		}
		s := "  dependencies:\n"
		for _, n := range names {
			s += "    - name: " + n + "\n      path: ../" + n + "\n"
		}
		return s
	}
	files := map[string]string{
		"app/piri.yaml":      manifestYAML("app", "application", deps("redis", "postgres")),
		"app/main.star":      cm("app"),
		"redis/piri.yaml":    manifestYAML("redis", "application", deps("common")),
		"redis/main.star":    cm("redis"),
		"postgres/piri.yaml": manifestYAML("postgres", "application", "  dependencies:\n    - name: common\n      path: ../common2\n"),
		"postgres/main.star": cm("postgres"),
		"common/piri.yaml":   manifestYAML("common", "application", ""),
		"common/main.star":   cm("redis-common"),
		"common2/piri.yaml":  manifestYAML("common", "application", ""),
		"common2/main.star":  cm("postgres-common"),
	}
	dir := filepath.Join(tree(t, files), "app")
	render := func(source string) []string {
		t.Helper()
		ts := []transform.Transform{{Labels: map[string]string{"hit": "yes"}, Target: &transform.Target{Source: source}}}
		res, err := Render(Request{Package: dir, ReleaseName: "r", Namespace: "ns", Transforms: ts})
		if err != nil {
			t.Fatalf("source %q: %v", source, err)
		}
		var hit []string
		for _, o := range res.Objects() {
			md := o.Data["metadata"].(map[string]any)
			if l, _ := md["labels"].(map[string]any); l["hit"] == "yes" {
				hit = append(hit, o.Name())
			}
			if o.Name() == "redis-common" && md["annotations"].(map[string]any)[AnnotationSource] != "common@1.2.0" {
				t.Errorf("annotation changed: %v", md["annotations"])
			}
		}
		sort.Strings(hit)
		return hit
	}
	for _, tc := range []struct{ source, want string }{
		{"self", "app"},
		{"redis", "redis redis-common"},
		{"redis/common", "redis-common"},
		{"postgres/common", "postgres-common"},
		{"postgres", "postgres postgres-common"},
	} {
		if got := strings.Join(render(tc.source), " "); got != tc.want {
			t.Errorf("source %q matches %q, want %q", tc.source, got, tc.want)
		}
	}
	// A bare inner alias isn't a top-level dependency: no match, which is
	// an error unless the transform is optional.
	ts := []transform.Transform{{Labels: map[string]string{"hit": "yes"}, Target: &transform.Target{Source: "common"}}}
	if _, err := Render(Request{Package: dir, Transforms: ts}); err == nil || !strings.Contains(err.Error(), "matches no objects") {
		t.Errorf("source common: want a no-match error, got %v", err)
	}
}
