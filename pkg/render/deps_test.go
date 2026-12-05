package render

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// tree writes several packages under one directory: files are keyed
// "<pkg>/<path>". It returns the directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func manifestYAML(name, typ, extra string) string {
	return "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: " + name + "\n  version: 1.2.0\nspec:\n  type: " + typ + "\n" + extra
}

const serviceMonitorCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: servicemonitors.monitoring.coreos.com
spec:
  group: monitoring.coreos.com
  names: {kind: ServiceMonitor, plural: servicemonitors}
  scope: Namespaced
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            apiVersion: {type: string}
            kind: {type: string}
            metadata: {type: object}
            spec:
              type: object
              required: [selector]
              properties:
                jobLabel: {type: string}
                selector:
                  type: object
                  properties:
                    matchLabels:
                      type: object
                      additionalProperties: {type: string}
                endpoints:
                  type: array
                  items:
                    type: object
                    properties:
                      port: {type: string}
                      interval: {type: string}
                      targetPort:
                        x-kubernetes-int-or-string: true
                        anyOf: [{type: integer}, {type: string}]
`

func depTree(t *testing.T, mainStar string, extraFiles map[string]string) string {
	files := map[string]string{
		"app/piri.yaml": manifestYAML("app", "application", `  dependencies:
    - name: redis
      path: ../redis
      version: ^1.0.0
    - name: common
      path: ../common
    - name: monitoring
      path: ../monitoring
`),
		"app/schema.star": `load("@std//schema", "s")
schema = s.object(
    redis = s.object(
        enabled = s.bool(default = True),
        config = s.dep("redis", default = {"replicas": 2}),
    ),
)
`,
		"app/main.star":   mainStar,
		"redis/piri.yaml": manifestYAML("redis", "application", ""),
		"redis/schema.star": `load("@std//schema", "s")
schema = s.object(
    replicas = s.int(default = 1, minimum = 1),
    image = s.string(default = "redis:7"),
)
`,
		"redis/main.star": `load("@k8s//apps/v1", "StatefulSet")
load("@k8s//core/v1", "Service")
def main(ctx):
    labels = {"app": ctx.release.name}
    return [
        StatefulSet(
            metadata = {"name": ctx.release.name},
            spec = {
                "replicas": ctx.values.replicas,
                "serviceName": ctx.release.name,
                "selector": {"matchLabels": labels},
                "template": {"metadata": {"labels": labels}, "spec": {"containers": [{"name": "redis", "image": ctx.values.image}]}},
            },
        ),
        Service(metadata = {"name": ctx.release.name}, spec = {"selector": labels, "ports": [{"port": 6379}]}),
    ]

def notes(ctx):
    return "redis at " + ctx.release.name
`,
		"common/piri.yaml": manifestYAML("common", "library", ""),
		"common/lib.star": `load("//lib/names.star", "suffix")
def name(ctx, s):
    return ctx.release.name + suffix(s)
`,
		"common/lib/names.star": `def suffix(s):
    return "-" + s
`,
		"monitoring/piri.yaml":                manifestYAML("monitoring", "library", "  crds:\n    typesOnly: [crds/*.yaml]\n"),
		"monitoring/crds/servicemonitor.yaml": serviceMonitorCRD,
		"monitoring/lib.star": `load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")
def service_monitor(name, port):
    return ServiceMonitor(
        metadata = {"name": name},
        spec = {"selector": {"matchLabels": {"app": name}}, "endpoints": [{"port": port}]},
    )
`,
	}
	for k, v := range extraFiles {
		files[k] = v
	}
	return filepath.Join(tree(t, files), "app")
}

func TestDependencyRender(t *testing.T) {
	dir := depTree(t, `load("@common", "name")
load("@monitoring", "service_monitor")
load("@k8s//core/v1", "ConfigMap")
def main(ctx):
    v = ctx.values
    redis = ctx.deps.redis.render(values = v.redis.config) if v.redis.enabled else None
    return [
        ConfigMap(metadata = {"name": name(ctx, "config")}, data = {"redis": redis.notes}),
        redis,
        service_monitor("web", "http"),
    ]
`, nil)
	res, err := Render(Request{Package: dir, ReleaseName: "web", Namespace: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, o := range res.Objects() {
		refs = append(refs, o.Ref())
	}
	want := "ConfigMap prod/web-config, Service prod/web-redis, monitoring.coreos.com/ServiceMonitor prod/web, apps/StatefulSet prod/web-redis"
	if got := strings.Join(refs, ", "); got != want {
		t.Fatalf("objects:\n got %s\nwant %s", got, want)
	}
	for _, o := range res.Objects() {
		ann := o.Data["metadata"].(map[string]any)["annotations"].(map[string]any)
		src, has := ann[AnnotationSource]
		if strings.HasSuffix(o.Name(), "-redis") {
			if src != "redis@1.2.0" {
				t.Errorf("%s: source annotation = %v", o.Ref(), src)
			}
			if o.Package != "redis@1.2.0" || !strings.HasPrefix(o.Source, "main.star:") {
				t.Errorf("%s: origin = %q", o.Ref(), o.Origin())
			}
		} else if has {
			t.Errorf("%s: unexpected source annotation", o.Ref())
		}
		if o.Kind() == "StatefulSet" {
			if r := o.Data["spec"].(map[string]any)["replicas"]; r != int64(2) {
				t.Errorf("replicas = %v, want the s.dep default 2", r)
			}
		}
		if o.Kind() == "ConfigMap" && o.Data["data"].(map[string]any)["redis"] != "redis at web-redis" {
			t.Errorf("notes: %v", o.Data["data"])
		}
		if o.Kind() == "ServiceMonitor" && (!o.Typed || o.Package != "monitoring@1.2.0") {
			t.Errorf("ServiceMonitor: typed=%v origin=%q", o.Typed, o.Origin())
		}
	}
	out, err := res.YAML(OutputOptions{SourceComments: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "# Source: redis@1.2.0 main.star:") {
		t.Errorf("missing dependency source comment:\n%s", out)
	}

	// User values reach the dependency through s.dep, and are validated
	// against its schema.
	res, err = Render(Request{Package: dir, Sets: []SetArg{{Arg: "redis.config.replicas=5"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Objects() {
		if o.Kind() == "StatefulSet" && o.Data["spec"].(map[string]any)["replicas"] != int64(5) {
			t.Errorf("replicas = %v, want 5", o.Data["spec"].(map[string]any)["replicas"])
		}
	}
	wantErr(t, renderErr(t, Request{Package: dir, Sets: []SetArg{{Arg: "redis.config.replicaz=5"}}}),
		`unknown key ".redis.config.replicaz"`, `did you mean "replicas"?`)
	wantErr(t, renderErr(t, Request{Package: dir, Sets: []SetArg{{Arg: "redis.config.replicas=0"}}}),
		`.redis.config.replicas`)
}

func TestDependencyResultMethods(t *testing.T) {
	dir := depTree(t, `load("@k8s//core/v1", "ConfigMap")
def main(ctx):
    a = ctx.deps.redis.render()
    b = ctx.deps.redis.render(name = "cache", values = {"replicas": 3})
    if ctx.deps.redis.render() != a:
        fail("render() is not memoized")
    sts = b.find(kind = "StatefulSet")
    sts.spec.replicas = 9  # a copy: doesn't change b
    only_svc = a.filter(lambda o: o.kind == "Service")
    renamed = b.map(lambda o: o if o.kind == "Service" else None)
    return [
        only_svc,
        renamed,
        ConfigMap(metadata = {"name": "info"}, data = {
            "phases": ",".join([p.name for p in a.phases()]),
            "count": str(len(a.objects())),
            "b_replicas": str(b.find(kind = "StatefulSet").spec.replicas),
            "copy_replicas": str(sts.spec.replicas),
        }),
    ]
`, nil)
	res, err := Render(Request{Package: dir, ReleaseName: "web"})
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	var info map[string]any
	for _, o := range res.Objects() {
		refs = append(refs, o.Ref())
		if o.Name() == "info" {
			info = o.Data["data"].(map[string]any)
		}
	}
	if got := strings.Join(refs, ", "); got != "ConfigMap default/info, Service default/cache, Service default/web-redis" {
		t.Errorf("objects: %s", got)
	}
	if info["phases"] != "main" || info["count"] != "2" || info["b_replicas"] != "3" || info["copy_replicas"] != "9" {
		t.Errorf("info = %v", info)
	}
}

func TestDependencyErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		main  string
		extra map[string]string
		want  []string
	}{
		"dependency eval error shows both packages": {
			main:  "def main(ctx):\n    return [ctx.deps.redis.render()]\n",
			extra: map[string]string{"redis/main.star": "def main(ctx):\n    fail(\"boom\")\n"},
			want:  []string{"boom", "--> redis@1.2.0 main.star:2:", "called from main.star:2:"},
		},
		"bad values passed by the parent": {
			main: "def main(ctx):\n    return [ctx.deps.redis.render(values = {\"replicas\": \"x\"})]\n",
			want: []string{`.replicas: want int`, "values passed to ctx.deps.redis.render() at main.star:2:", "in the values of dependency redis (redis@1.2.0)"},
		},
		"library is not renderable": {
			main: "def main(ctx):\n    return [ctx.deps.common.render()]\n",
			want: []string{"common@1.2.0 is a library package; load() its functions instead"},
		},
		"unknown alias": {
			main: "def main(ctx):\n    return [ctx.deps.rediss.render()]\n",
			want: []string{`ctx.deps has no dependency "rediss"`, `did you mean "redis"?`},
		},
		"dependency can't read parent files": {
			main:  "def main(ctx):\n    return [ctx.deps.redis.render()]\n",
			extra: map[string]string{"app/files/secret.txt": "x", "redis/main.star": "def main(ctx):\n    ctx.files.read(\"files/secret.txt\")\n    return []\n"},
			want:  []string{"ctx.files.read:", "files/secret.txt", "--> redis@1.2.0 main.star:2:"},
		},
		"no transitive loads": {
			main: "load(\"@common//../redis/main.star\", \"main\")\n",
			want: []string{"escapes the package root"},
		},
		"crd types of transitive deps aren't visible": {
			main:  "def main(ctx):\n    return [ctx.deps.redis.render()]\n",
			extra: map[string]string{"redis/main.star": "load(\"@crd//monitoring.coreos.com/v1\", \"ServiceMonitor\")\ndef main(ctx):\n    return []\n"},
			want:  []string{"no CRD in spec.crds.install or spec.crds.typesOnly of redis@1.2.0"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := depTree(t, tc.main, tc.extra)
			wantErr(t, renderErr(t, Request{Package: dir}), tc.want...)
		})
	}
}

func TestDependencyResolution(t *testing.T) {
	dir := tree(t, map[string]string{
		"a/piri.yaml": manifestYAML("a", "application", "  dependencies:\n    - name: b\n      path: ../b\n"),
		"a/main.star": "def main(ctx):\n    return []\n",
		"b/piri.yaml": manifestYAML("b", "library", "  dependencies:\n    - name: a\n      path: ../a\n"),
	})
	wantErr(t, renderErr(t, Request{Package: filepath.Join(dir, "a")}), "dependency cycle")

	dir = tree(t, map[string]string{
		"a/piri.yaml": manifestYAML("a", "application", "  dependencies:\n    - name: b\n      path: ../b\n      version: ^2.0.0\n"),
		"a/main.star": "def main(ctx):\n    return []\n",
		"b/piri.yaml": manifestYAML("b", "library", ""),
	})
	wantErr(t, renderErr(t, Request{Package: filepath.Join(dir, "a")}), `b@1.2.0 doesn't satisfy version "^2.0.0"`)

	dir = tree(t, map[string]string{
		"a/piri.yaml": manifestYAML("a", "application", "  dependencies:\n    - name: b\n      ref: oci://ghcr.io/x/b\n      version: ^1.0.0\n"),
		"a/main.star": "def main(ctx):\n    return []\n",
	})
	wantErr(t, renderErr(t, Request{Package: filepath.Join(dir, "a")}), "no piri.lock; run piri deps update")

	// Depth limit: a chain of 18 libraries.
	files := map[string]string{"p0/main.star": "def main(ctx):\n    return []\n"}
	for i := 0; i < 18; i++ {
		typ := "library"
		if i == 0 {
			typ = "application"
		}
		files[filepath.ToSlash(filepath.Join("p"+itoa(i), "piri.yaml"))] = manifestYAML("p"+itoa(i), typ, "  dependencies:\n    - name: d\n      path: ../p"+itoa(i+1)+"\n")
	}
	files["p18/piri.yaml"] = manifestYAML("p18", "library", "")
	dir = tree(t, files)
	wantErr(t, renderErr(t, Request{Package: filepath.Join(dir, "p0")}), "dependency depth limit of 16 exceeded")
}

func itoa(i int) string { return strconv.Itoa(i) }

func TestCRDTypes(t *testing.T) {
	dir := pkg(t, map[string]string{
		"piri.yaml":       strings.Replace(testManifest, "spec:\n", "spec:\n  crds:\n    install: [crds/*.yaml]\n", 1),
		"crds/sm.yaml":    serviceMonitorCRD,
		"main.star":       "load(\"@crd//monitoring.coreos.com/v1\", \"ServiceMonitor\")\ndef main(ctx):\n    sm = ServiceMonitor(metadata = {\"name\": \"x\"}, spec = {\"selector\": {}, \"endpoints\": []})\n    sm.spec.endpoints.append({\"port\": \"http\", \"targetPort\": 8080})\n    return [sm, {\"apiVersion\": \"monitoring.coreos.com/v1\", \"kind\": \"ServiceMonitor\", \"metadata\": {\"name\": \"y\"}, \"spec\": {\"selector\": {}}}]\n",
		"bad.star":        "load(\"@crd//monitoring.coreos.com/v1\", \"ServiceMonitor\")\nx = ServiceMonitor(spec = {\"endpoint\": []})\n",
		"schema.star":     "load(\"@std//schema\", \"s\")\nschema = s.object(sm = s.crd(\"monitoring.coreos.com/v1\", \"ServiceMonitor\", optional = True))\n",
		"tests/x/.keep":   "",
		"files/unused.md": "",
	})
	res, err := Render(Request{Package: dir})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range res.Objects() {
		got = append(got, o.Phase+":"+o.Ref())
	}
	if s := strings.Join(got, ", "); s != "crds:apiextensions.k8s.io/CustomResourceDefinition servicemonitors.monitoring.coreos.com, main:monitoring.coreos.com/ServiceMonitor default/x, main:monitoring.coreos.com/ServiceMonitor default/y" {
		t.Errorf("objects: %s", s)
	}
	// Unknown fields fail at the call site, typed like @k8s.
	os.WriteFile(filepath.Join(dir, "main.star"), []byte("load(\"//bad.star\", \"x\")\ndef main(ctx):\n    return []\n"), 0o644)
	wantErr(t, renderErr(t, Request{Package: dir}), `has unknown key "endpoint"`, `did you mean "endpoints"?`, "--> bad.star:2:")
	// Required fields and untyped dicts are checked in Normalize.
	os.WriteFile(filepath.Join(dir, "main.star"), []byte("def main(ctx):\n    return [{\"apiVersion\": \"monitoring.coreos.com/v1\", \"kind\": \"ServiceMonitor\", \"metadata\": {\"name\": \"y\"}, \"spec\": {\"jobLabel\": 1}}]\n"), 0o644)
	wantErr(t, renderErr(t, Request{Package: dir}), `missing required field "selector"`, "spec.jobLabel: want string")
	// s.crd values are validated.
	os.WriteFile(filepath.Join(dir, "main.star"), []byte("def main(ctx):\n    return []\n"), 0o644)
	wantErr(t, renderErr(t, Request{Package: dir, Sets: []SetArg{{Arg: "sm.spec.jobLabell=x"}}}), `unknown`, "jobLabell")
}

// None in values passed from Starlark unsets a value, like null in YAML.
func TestDependencyValuesNone(t *testing.T) {
	dir := depTree(t, `def main(ctx):
    return [ctx.deps.redis.render(values = {"replicas": None, "image": "redis:8"})]
`, nil)
	res, err := Render(Request{Package: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Objects() {
		if o.Kind() == "StatefulSet" && o.Data["spec"].(map[string]any)["replicas"] != int64(1) {
			t.Errorf("replicas = %v, want the dependency default 1", o.Data["spec"].(map[string]any)["replicas"])
		}
	}
}

func TestCRDTypeAtPath(t *testing.T) {
	dir := pkg(t, map[string]string{
		"piri.yaml":    strings.Replace(testManifest, "spec:\n", "spec:\n  crds:\n    typesOnly: [crds/*.yaml]\n", 1),
		"crds/sm.yaml": serviceMonitorCRD,
		"main.star": `load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")
Endpoint = ServiceMonitor.type("spec.endpoints[]")
Selector = ServiceMonitor.type("spec.selector")

def endpoint(port):
    e = Endpoint(port = port)
    e.interval = "30s"
    return e

def main(ctx):
    sm = ServiceMonitor(metadata = {"name": "x"}, spec = {"selector": Selector(matchLabels = {"app": "x"})})
    sm.spec.endpoints = [endpoint("http")]
    return [sm]
`,
	})
	res, err := Render(Request{Package: dir})
	if err != nil {
		t.Fatal(err)
	}
	spec := res.Objects()[0].Data["spec"].(map[string]any)
	if ep := spec["endpoints"].([]any)[0].(map[string]any); ep["port"] != "http" || ep["interval"] != "30s" {
		t.Errorf("endpoint = %v", ep)
	}
	for src, want := range map[string]string{
		`x = ServiceMonitor.type("spec.endpoints[]")(prot = "http")`: `unknown field "prot"`,
		`x = ServiceMonitor.type("spec.endpoint[]")`:                 `spec has no field "endpoint"`,
		`x = ServiceMonitor.type("spec.endpoints")`:                  `spec.endpoints is a list, not an object; add "[]" for its items`,
		`x = ServiceMonitor.type("spec.jobLabel")`:                   `spec.jobLabel is a string, not an object`,
		`x = ServiceMonitor.type("spec[]")`:                          `spec is an object, not a list or map`,
		`x = ServiceMonitor.type("spec..x")`:                         `invalid path segment`,
	} {
		os.WriteFile(filepath.Join(dir, "main.star"), []byte("load(\"@crd//monitoring.coreos.com/v1\", \"ServiceMonitor\")\n"+src+"\ndef main(ctx):\n    return []\n"), 0o644)
		wantErr(t, renderErr(t, Request{Package: dir}), want)
	}
}

func TestMainReturnsRenderResult(t *testing.T) {
	dir := depTree(t, `def main(ctx):
    return ctx.deps.redis.render(values = ctx.values.redis.config)
`, nil)
	res, err := Render(Request{Package: dir, ReleaseName: "web", Namespace: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Objects()) == 0 {
		t.Fatal("no objects")
	}
	for _, o := range res.Objects() {
		if o.AliasPath != "redis" {
			t.Errorf("%s comes from %q, want redis", o.Ref(), o.AliasPath)
		}
	}
}

func TestRenderedCRDGivesScope(t *testing.T) {
	dir := tree(t, map[string]string{
		"app/piri.yaml": manifestYAML("app", "application", ""),
		"app/main.star": `def main(ctx):
    return [
        {"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
         "metadata": {"name": "widgets.example.com"},
         "spec": {"group": "example.com", "scope": "Namespaced",
                  "names": {"kind": "Widget", "plural": "widgets", "singular": "widget", "listKind": "WidgetList"},
                  "versions": [{"name": "v1", "served": True, "storage": True,
                                "schema": {"openAPIV3Schema": {"type": "object", "x-kubernetes-preserve-unknown-fields": True}}}]}},
        {"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "w"}},
    ]
`,
	}) + "/app"
	res, err := Render(Request{Package: dir, Namespace: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Objects() {
		if o.Kind() == "Widget" && o.Namespace() != "prod" {
			t.Errorf("Widget namespace %q, want prod", o.Namespace())
		}
	}
	for _, w := range res.Warnings {
		if strings.Contains(w.Message, "unknown kind") {
			t.Errorf("unexpected warning: %s", w.Message)
		}
	}
}
