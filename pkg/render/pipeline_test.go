package render

import (
	"fmt"
	"os"
	"path/filepath"
	"piri.dev/piri/pkg/policy"
	"strings"
	"testing"

	"piri.dev/piri/pkg/values"
)

const testManifest = `apiVersion: piri.dev/v1alpha1
kind: Package
metadata:
  name: t
  version: 1.0.0
spec:
  type: application
`

// pkg writes a package with the given files (piri.yaml added if absent).
func pkg(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if _, ok := files["piri.yaml"]; !ok {
		files["piri.yaml"] = testManifest
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func renderErr(t *testing.T, req Request) error {
	t.Helper()
	_, err := Render(req)
	if err == nil {
		t.Fatal("expected an error")
	}
	return err
}

func wantErr(t *testing.T, err error, substrs ...string) {
	t.Helper()
	for _, s := range substrs {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error does not contain %q:\n%v", s, err)
		}
	}
}

func TestNormalizeDefaultsAndOwnership(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `
load("@k8s//core/v1", "ConfigMap", "Namespace")
def main(ctx):
    return [
        ConfigMap(metadata = {"name": "a"}),
        {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "b", "namespace": "other"}},
        Namespace(metadata = {"name": "ns1"}),
    ]
`})
	res, err := Render(Request{PackageDir: dir, ReleaseName: "rel", Namespace: "prod", SkipPolicy: true})
	if err != nil {
		t.Fatal(err)
	}
	objs := res.Objects()
	if objs[0].Kind() != "Namespace" {
		t.Fatalf("Namespace must sort first (wave 1), got %s", objs[0].Ref())
	}
	if objs[0].Namespace() != "" {
		t.Errorf("cluster-scoped object got a namespace")
	}
	byName := map[string]*Object{}
	for _, o := range objs {
		byName[o.Name()] = o
	}
	if ns := byName["a"].Namespace(); ns != "prod" {
		t.Errorf("a: namespace = %q, want release namespace", ns)
	}
	if ns := byName["b"].Namespace(); ns != "other" {
		t.Errorf("b: explicit namespace overwritten: %q", ns)
	}
	labels := byName["a"].Data["metadata"].(map[string]any)["labels"].(map[string]any)
	if labels[LabelManagedBy] != "piri" || labels[LabelRelease] != "rel" {
		t.Errorf("ownership labels missing: %v", labels)
	}
	if byName["a"].Source != "main.star:5:18" || byName["b"].Source != "main.star:6:9" {
		t.Errorf("sources: typed=%q dict=%q", byName["a"].Source, byName["b"].Source)
	}
}

func TestNormalizeErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		main string
		want []string
	}{
		"cluster scoped with namespace": {
			`load("@k8s//rbac.authorization.k8s.io/v1", "ClusterRole")
def main(ctx):
    return [ClusterRole(metadata = {"name": "r", "namespace": "x"})]`,
			[]string{"cluster-scoped and must not set metadata.namespace"},
		},
		"duplicate": {
			`load("@k8s//core/v1", "ConfigMap")
def main(ctx):
    return [ConfigMap(metadata = {"name": "a"}), {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "a"}}]`,
			[]string{"duplicate object ConfigMap default/a", "main.star:3:22", "main.star:3:50"},
		},
		"missing required": {
			`load("@k8s//apps/v1", "Deployment")
def main(ctx):
    return [Deployment(metadata = {"name": "d"}, spec = {"template": {}})]`,
			[]string{`Deployment/d.spec: missing required field "selector"`},
		},
		"untyped dict validated": {
			`def main(ctx):
    return [{"apiVersion": "v1", "kind": "Service", "metadata": {"name": "s"}, "spec": {"portz": []}}]`,
			[]string{`Service/s.spec: unknown field "portz"`, "main.star:2:89", `hint: did you mean "ports"?`},
		},
		"in-place list mutation validated": {
			`load("@k8s//core/v1", "Pod")
def main(ctx):
    p = Pod(metadata = {"name": "p"}, spec = {"containers": [{"name": "c"}]})
    p.spec.containers.append({"name": "d", "imagee": "x"})
    return [p]`,
			[]string{`append: spec.containers[1]: unknown field "imagee"`, "main.star:4:"},
		},
		"missing name": {
			`def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap"}]`,
			[]string{"metadata.name is required"},
		},
		"sub-object returned": {
			`load("@k8s//core/v1", "Container")
def main(ctx):
    return [Container(name = "x")]`,
			[]string{"Container is not a top-level Kubernetes kind"},
		},
		"bad return": {
			`def main(ctx):
    return "nope"`,
			[]string{"main(ctx) must return a list"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantErr(t, renderErr(t, Request{PackageDir: pkg(t, map[string]string{"main.star": tc.main})}), tc.want...)
		})
	}
}

func TestUnknownKindWarnsOrFails(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `
def main(ctx):
    return [{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "w"}}]
`})
	res, err := Render(Request{PackageDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0].Message, "unknown kind example.com/v1 Widget") {
		t.Errorf("warnings = %v", res.Warnings)
	}
	wantErr(t, renderErr(t, Request{PackageDir: dir, StrictKinds: true}), "unknown kind")
}

func TestPhases(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `
load("@k8s//apiextensions.k8s.io/v1", "CustomResourceDefinition")
load("@k8s//batch/v1", "Job")
load("@k8s//core/v1", "ConfigMap")
load("@std//lifecycle", "phase")
def main(ctx):
    job = Job(metadata = {"name": "j"}, spec = {"template": {"spec": {"containers": [{"name": "c", "image": "i"}], "restartPolicy": "Never"}}})
    return [
        phase("post", [ConfigMap(metadata = {"name": "after"})], order = 10),
        ConfigMap(metadata = {"name": "app"}),
        phase("pre", [job, None], order = -10, wait = "complete", cleanup = "on_success"),
        CustomResourceDefinition(metadata = {"name": "widgets.example.com"}, spec = {
            "group": "example.com", "scope": "Namespaced",
            "names": {"plural": "widgets", "kind": "Widget"},
            "versions": [{"name": "v1", "served": True, "storage": True}],
        }),
    ]
`})
	res, err := Render(Request{PackageDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range res.Phases {
		names = append(names, p.Name)
	}
	if got := strings.Join(names, ","); got != "crds,pre,main,post" {
		t.Fatalf("phase order = %s", got)
	}
	if p := res.Phases[1]; p.Wait != "complete" || p.Cleanup != "on_success" || len(p.Objects) != 1 {
		t.Errorf("pre phase = %+v", p)
	}
	ann := res.Phases[1].Objects[0].Data["metadata"].(map[string]any)["annotations"].(map[string]any)
	if ann[AnnotationPhase] != "pre" {
		t.Errorf("phase annotation = %v", ann[AnnotationPhase])
	}
}

func TestPhaseValidation(t *testing.T) {
	for main, want := range map[string]string{
		`phase("main", [])`:                 "built-in phase",
		`phase("x", [], wait = "forever")`:  "wait must be one of",
		`phase("x", [], when = ["deploy"])`: "when must be one of",
		`phase("x", [], timeout = "soon")`:  "timeout",
		`phase("x", [phase("y", [])])`:      "cannot be nested",
	} {
		dir := pkg(t, map[string]string{"main.star": "load(\"@std//lifecycle\", \"phase\")\ndef main(ctx):\n    return [" + main + "]\n"})
		wantErr(t, renderErr(t, Request{PackageDir: dir}), want)
	}
}

func TestValuesPipeline(t *testing.T) {
	dir := pkg(t, map[string]string{
		"schema.star": `
load("@std//schema", "s")
schema = s.object(
    replicas = s.int(default = 1, minimum = 0),
    name = s.string(optional = True),
    labels = s.map(s.string(), default = {}),
)
def validate(v):
    if v.replicas > 5:
        return [s.error(".replicas", "at most 5")]
`,
		"main.star": `
load("@k8s//core/v1", "ConfigMap")
def main(ctx):
    v = ctx.values
    return [ConfigMap(metadata = {"name": v.name or "default-name", "labels": v.labels}, data = {"r": str(v.replicas)})]
`,
		"prod.yaml": "replicas: 3\nlabels:\n  team: a\n",
	})
	set, err := values.ParseSet(values.SetInfer, "name=from-flag")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Render(Request{PackageDir: dir, ValuesFiles: []string{filepath.Join(dir, "prod.yaml")}, Layers: []*values.Values{set}})
	if err != nil {
		t.Fatal(err)
	}
	o := res.Objects()[0]
	if o.Name() != "from-flag" || o.Data["data"].(map[string]any)["r"] != "3" {
		t.Errorf("object = %v", o.Data)
	}

	setBad, _ := values.ParseSet(values.SetInfer, "replicas=9")
	wantErr(t, renderErr(t, Request{PackageDir: dir, Layers: []*values.Values{setBad}}),
		"error[values]: .replicas: at most 5 (from --set replicas=9)")

	f := filepath.Join(dir, "typo.yaml")
	os.WriteFile(f, []byte("replica: 2\n"), 0o644)
	wantErr(t, renderErr(t, Request{PackageDir: dir, ValuesFiles: []string{f}}),
		`unknown key ".replica"`, `hint: did you mean "replicas"?`, "typo.yaml:1")
}

func TestNoSchemaAcceptsAnyValues(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `
def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": ctx.values.get("name", "x")}}]
`})
	set, _ := values.ParseSet(values.SetInfer, "name=y")
	res, err := Render(Request{PackageDir: dir, Layers: []*values.Values{set}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Objects()[0].Name() != "y" {
		t.Errorf("name = %s", res.Objects()[0].Name())
	}
}

func TestKubeVersionChecks(t *testing.T) {
	dir := pkg(t, map[string]string{
		"piri.yaml": strings.Replace(testManifest, "spec:\n", "spec:\n  kube:\n    versions: \">=1.38.0\"\n", 1),
		"main.star": "def main(ctx):\n    return []\n",
	})
	wantErr(t, renderErr(t, Request{PackageDir: dir}), "supports Kubernetes >=1.38.0, target is 1.37")
	if _, err := Render(Request{PackageDir: dir, SkipKubeVersionCheck: true}); err != nil {
		t.Fatal(err)
	}
	wantErr(t, renderErr(t, Request{PackageDir: dir, KubeVersion: "1.20"}), "no Kubernetes 1.20 types bundled")
}

func TestKubeHas(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `
def main(ctx):
    data = {
        "apps": str(ctx.kube.has("apps/v1")),
        "deploy": str(ctx.kube.has("apps/v1/Deployment")),
        "alpha": str(ctx.kube.has("storagemigration.k8s.io/v1alpha1")),
        "sm": str(ctx.kube.has("monitoring.coreos.com/v1/ServiceMonitor")),
        "version": ctx.kube.version.string,
    }
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c"}, "data": data}]
`})
	res, err := Render(Request{PackageDir: dir, KubeVersion: "1.34.4", APIVersions: []string{"monitoring.coreos.com/v1/ServiceMonitor"}})
	if err != nil {
		t.Fatal(err)
	}
	data := res.Objects()[0].Data["data"].(map[string]any)
	want := map[string]any{"apps": "True", "deploy": "True", "alpha": "False", "sm": "True", "version": "1.34.4"}
	for k, v := range want {
		if data[k] != v {
			t.Errorf("%s = %v, want %v", k, data[k], v)
		}
	}
}

func TestLibraryCannotRender(t *testing.T) {
	dir := pkg(t, map[string]string{"piri.yaml": strings.Replace(testManifest, "type: application", "type: library", 1)})
	wantErr(t, renderErr(t, Request{PackageDir: dir}), "library package")
}

func TestResourceLimits(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `
def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c%d" % i}, "data": {"x": "y" * 1000}} for i in range(20)]
`})
	wantErr(t, renderErr(t, Request{PackageDir: dir, MaxObjects: 10}), "error[limits]: the render produced 20 objects, more than the limit of 10", "--max-objects")
	wantErr(t, renderErr(t, Request{PackageDir: dir, MaxSteps: 1 << 40}), "above the cap")
	res, err := Render(Request{PackageDir: dir, MaxOutput: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.YAML(OutputOptions{}); err == nil || !strings.Contains(err.Error(), "--max-output") {
		t.Errorf("output limit: %v", err)
	}

	files := map[string]string{"main.star": "load(\"//l0.star\", \"x\")\ndef main(ctx):\n    return []\n"}
	for i := 0; i < 70; i++ {
		files[fmt.Sprintf("l%d.star", i)] = fmt.Sprintf("load(\"//l%d.star\", \"x\")\n", i+1)
	}
	files["l70.star"] = "x = 1\n"
	wantErr(t, renderErr(t, Request{PackageDir: pkg(t, files)}), "load depth limit of 64 exceeded")
}

const widgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names: {kind: Widget, plural: widgets, singular: widget, listKind: WidgetList}
  scope: %s
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}
`

func TestPackageCRDs(t *testing.T) {
	main := `def main(ctx):
    return [{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "w"}},
            {"apiVersion": "ops.example.com/v1", "kind": "Gadget", "metadata": {"name": "g"}}]
`
	dir := pkg(t, map[string]string{
		"piri.yaml":         testManifest + "  crds:\n    install: [crds/*.yaml]\n    typesOnly: [types/*.yaml]\n",
		"crds/widget.yaml":  fmt.Sprintf(widgetCRD, "Namespaced"),
		"types/gadget.yaml": strings.NewReplacer("widgets.example.com", "gadgets.ops.example.com", "example.com", "ops.example.com", "Widget", "Gadget", "widget", "gadget").Replace(fmt.Sprintf(widgetCRD, "Cluster")),
		"main.star":         main,
	})
	res, err := Render(Request{PackageDir: dir, Namespace: "ns"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("CRD-backed kinds should not be unknown: %v", res.Warnings)
	}
	if res.Phases[0].Name != "crds" || len(res.Phases[0].Objects) != 1 || res.Phases[0].Objects[0].Source != "crds/widget.yaml" {
		t.Fatalf("crds phase = %+v", res.Phases[0])
	}
	byKind := map[string]*Object{}
	for _, o := range res.Objects() {
		byKind[o.Kind()] = o
	}
	if ns := byKind["Widget"].Namespace(); ns != "ns" {
		t.Errorf("namespaced CRD kind: namespace = %q", ns)
	}
	if ns := byKind["Gadget"].Namespace(); ns != "" {
		t.Errorf("cluster-scoped CRD kind got namespace %q", ns)
	}

	bad := pkg(t, map[string]string{"piri.yaml": testManifest + "  crds:\n    install: [crd/*.yaml]\n", "main.star": main})
	wantErr(t, renderErr(t, Request{PackageDir: bad}), `spec.crds.install: pattern "crd/*.yaml" matches no files`)
}

func TestSensitiveValueWarning(t *testing.T) {
	dir := pkg(t, map[string]string{
		"schema.star": `load("@std//schema", "s")
schema = s.object(password = s.string(default = "hunter22", sensitive = True), pin = s.string(default = "123", sensitive = True))
`,
		"main.star": `def main(ctx):
    v = ctx.values
    return [
        {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c"}, "data": {"dsn": "user:" + v.password + "@db", "pin": v.pin}},
        {"apiVersion": "v1", "kind": "Secret", "metadata": {"name": "s"}, "stringData": {"p": v.password}},
        {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "x", "annotations": {"pw": v.password}}, "spec": {"ports": [{"port": 1}]}},
    ]
`,
	})
	// PIRI005 also fires here (the password is in a Secret and a ConfigMap).
	wantErr(t, renderErr(t, Request{PackageDir: dir}), "PIRI005 ConfigMap default/c", "also stored in Secret default/s")
	res, err := Render(Request{PackageDir: dir, Policy: &policy.Config{Rules: map[string]policy.Level{"PIRI005": policy.Warn}}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range res.Warnings {
		if w.Stage == "policy" {
			continue
		}
		got = append(got, w.Message)
	}
	want := []string{
		`sensitive value .password flows into ConfigMap default/c .data["dsn"]`,
		`sensitive value .password flows into Service default/x .metadata.annotations["pw"]`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, w := range res.Warnings {
		if strings.Contains(w.Format(), "hunter22") {
			t.Error("warning must not print the sensitive value")
		}
	}
}

func TestProfileFile(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c"}, "data": {
        "sm": str(ctx.kube.has("monitoring.coreos.com/v1/ServiceMonitor")),
        "deploy": str(ctx.kube.has("apps/v1/Deployment")),
        "version": ctx.kube.version.string,
    }}, {"apiVersion": "monitoring.coreos.com/v1", "kind": "ServiceMonitor", "metadata": {"name": "m"}}]
`})
	prof := filepath.Join(t.TempDir(), "prof.yaml")
	os.WriteFile(prof, []byte(`apiVersion: piri.dev/v1alpha1
kind: KubeProfile
kubeVersion: 1.34.2-gke.100
apiResources:
  - {apiVersion: v1, kind: ConfigMap}
  - {apiVersion: monitoring.coreos.com/v1, kind: ServiceMonitor, namespaced: true}
`), 0o644)
	res, err := Render(Request{PackageDir: dir, ProfileFile: prof, Namespace: "ns"})
	if err != nil {
		t.Fatal(err)
	}
	cm := res.Objects()[0].Data["data"].(map[string]any)
	if cm["sm"] != "True" || cm["deploy"] != "False" || cm["version"] != "1.34.2-gke.100" {
		t.Errorf("profile not applied: %v", cm)
	}
	for _, o := range res.Objects() {
		if o.Kind() == "ServiceMonitor" && o.Namespace() != "ns" {
			t.Errorf("profile scope not used: %q", o.Namespace())
		}
	}
	wantErr(t, renderErr(t, Request{PackageDir: dir, ProfileFile: prof, KubeVersion: "1.34"}), "mutually exclusive")
}

func TestGeneratedSecretWarning(t *testing.T) {
	dir := pkg(t, map[string]string{"main.star": `load("@std//secrets", "generated")
def main(ctx):
    return [generated("pw", {"password": {"length": 16}})]
`})
	res, err := Render(Request{PackageDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Format() != "warning[render]: Secret default/pw: data is generated by piri apply; applied with kubectl, Argo CD or Flux the Secret is created empty" {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestM1Fixes(t *testing.T) {
	dir := pkg(t, map[string]string{
		"schema.star": `load("@std//schema", "s")
schema = s.object(
    replicas = s.int(default = 1),
    resources = s.k8s("core/v1", "ResourceRequirements", default = {"requests": {"cpu": "1", "memory": "1Mi"}, "limits": {"memory": "1Mi"}}),
    annotations = s.map(s.string(), default = {"a": "1"}),
)
`,
		"main.star": `load("@k8s//rbac.authorization.k8s.io/v1", "ClusterRole")
def main(ctx):
    return [ClusterRole(metadata = {"name": "system:foo", "annotations": ctx.values.annotations}, rules = []),
            {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c"}, "data": {"r": json.encode(ctx.values.resources)}}]
`,
	})
	res, err := Render(Request{PackageDir: dir, Sets: []SetArg{{Arg: "resources.requests.cpu=2,annotations.b=x"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Objects() {
		switch o.Kind() {
		case "ConfigMap":
			if got := o.Data["data"].(map[string]any)["r"]; got != `{"limits":{"memory":"1Mi"},"requests":{"cpu":2,"memory":"1Mi"}}` {
				t.Errorf("s.k8s default not merged: %v", got)
			}
		case "ClusterRole":
			ann := o.Data["metadata"].(map[string]any)["annotations"].(map[string]any)
			if ann["a"] != "1" || ann["b"] != "x" {
				t.Errorf("s.map default not merged: %v", ann)
			}
		}
	}
	wantErr(t, renderErr(t, Request{PackageDir: dir, Sets: []SetArg{{Arg: "replicaCount=2"}}}), `did you mean "replicas"?`)
}

// null resets a schema field to its default and deletes a key inside a map
// value, including a key that comes from the default.
func TestNullSemantics(t *testing.T) {
	dir := pkg(t, map[string]string{
		"schema.star": `load("@std//schema", "s")
schema = s.object(
    replicas = s.int(default = 2),
    resources = s.k8s("core/v1", "ResourceRequirements", default = {"requests": {"cpu": "1", "memory": "1Mi"}, "limits": {"cpu": "2", "memory": "1Mi"}}),
    annotations = s.map(s.string(), default = {"a": "1", "b": "2"}),
    image = s.object(default = {"tag": "x"}, repo = s.string(default = "r"), tag = s.string(default = "")),
)
`,
		"main.star": `def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c"}, "data": {"v": json.encode(ctx.values)}}]
`,
		"tests/null.yaml": "replicas: 5\nresources:\n  limits:\n    cpu: null\nannotations:\n  a: null\n  c: \"3\"\nunknownKey: null\n",
	})
	data := func(req Request) string {
		t.Helper()
		req.PackageDir = dir
		res, err := Render(req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Objects()[0].Data["data"].(map[string]any)["v"].(string)
	}
	got := data(Request{ValuesFiles: []string{filepath.Join(dir, "tests/null.yaml")}, Sets: []SetArg{{Arg: "replicas=null,image.tag=null"}}})
	want := `{"annotations":{"b":"2","c":"3"},"image":{"repo":"r","tag":""},"replicas":2,"resources":{"limits":{"memory":"1Mi"},"requests":{"cpu":"1","memory":"1Mi"}}}`
	if got != want {
		t.Errorf("null semantics:\n got %s\nwant %s", got, want)
	}
	// A null for a whole field resets it to its default.
	if got := data(Request{Sets: []SetArg{{Arg: "resources.limits.cpu=5"}, {Arg: "resources=null"}}}); !strings.Contains(got, `"limits":{"cpu":"2","memory":"1Mi"}`) {
		t.Errorf("resources=null: %s", got)
	}
	// A later layer can set the key again.
	if got := data(Request{Sets: []SetArg{{Arg: "annotations.a=null"}, {Arg: "annotations.a=z"}}}); !strings.Contains(got, `"annotations":{"a":"z","b":"2"}`) {
		t.Errorf("re-set after null: %s", got)
	}
}
