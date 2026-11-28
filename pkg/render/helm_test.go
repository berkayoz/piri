package render

import (
	"context"
	"strings"
	"testing"

	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/helmcompat/helmtest"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/transform"
)

const demoChart = "../helmcompat/testdata/demo"

func demoArchive(t *testing.T) *helmcompat.Chart {
	t.Helper()
	ch, err := helmcompat.LoadPath(demoChart)
	if err != nil {
		t.Fatal(err)
	}
	ch, err = helmcompat.Load(ch.Archive)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// helmTree writes a package with a helm: dependency on the demo chart in a
// test chart repository, and locks it.
func helmTree(t *testing.T, mainStar, schemaStar string) (string, *resolve.Resolver) {
	t.Helper()
	repo := helmtest.Repo(t, demoArchive(t))
	dir := tree(t, map[string]string{
		"app/piri.yaml": manifestYAML("app", "application", `  dependencies:
    - name: demo
      helm: {repo: "`+repo+`", chart: demo}
      version: 0.1.x
`),
		"app/main.star":   mainStar,
		"app/schema.star": schemaStar,
	}) + "/app"
	rs := &resolve.Resolver{CacheDir: t.TempDir()}
	lf, err := rs.Update(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if e := lf.Packages["demo"]; e == nil || e.Helm == nil || e.Helm.Chart != "demo" || e.Version != "0.1.0" || e.Digest == "" {
		t.Fatalf("lock entry: %+v", e)
	}
	if err := lf.Write(dir); err != nil {
		t.Fatal(err)
	}
	return dir, rs
}

func phaseByName(res *Result, name string) *Phase {
	for _, p := range res.Phases {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func objectNamed(res *Result, kind, name string) *Object {
	for _, o := range res.Objects() {
		if o.Kind() == kind && o.Name() == name {
			return o
		}
	}
	return nil
}

func TestHelmDependency(t *testing.T) {
	dir, rs := helmTree(t, `
def main(ctx):
    d = ctx.deps.demo.render(values = ctx.values.demo)
    return [d]

def notes(ctx):
    return ctx.deps.demo.render(values = ctx.values.demo).notes
`, `
load("@std//schema", "s")
schema = s.object(demo = s.dep("demo", default = {"replicas": 2}))
`)
	res, err := Render(Request{Package: dir, Resolver: rs, ReleaseName: "web", Namespace: "prod", Sets: []SetArg{{Arg: "demo.image=nginx:1.28"}}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range res.Phases {
		names = append(names, p.Name)
	}
	if got := strings.Join(names, ","); got != "crds,demo-pre,demo-pre-delete,main,demo-post" {
		t.Fatalf("phases %s", got)
	}
	pre := phaseByName(res, "demo-pre")
	if pre.Order != -50 || strings.Join(pre.When, ",") != "install,upgrade" || pre.Cleanup != "on_success" || pre.Wait != "complete" {
		t.Errorf("demo-pre: %+v", pre)
	}
	if len(pre.Objects) != 2 || pre.Objects[0].Kind() != "Job" || pre.Objects[1].Kind() != "ConfigMap" {
		t.Errorf("hook weight -5 must come first: %v", pre.Objects)
	}
	job := pre.Objects[0]
	ann := job.meta()["annotations"].(map[string]any)
	if ann[AnnotationWeight] != "-5" || ann[AnnotationSource] != "demo@0.1.0" {
		t.Errorf("job annotations: %v", ann)
	}
	for k := range ann {
		if strings.HasPrefix(k, "helm.sh/hook") {
			t.Errorf("hook annotation %s must be removed", k)
		}
	}
	if post := phaseByName(res, "demo-post"); post.Order != 50 || strings.Join(post.When, ",") != "install" || post.Cleanup != "before_next" {
		t.Errorf("demo-post: %+v", post)
	}
	if del := phaseByName(res, "demo-pre-delete"); strings.Join(del.When, ",") != "uninstall" || del.Cleanup != "always" {
		t.Errorf("demo-pre-delete: %+v", del)
	}

	d := objectNamed(res, "Deployment", "web-demo-demo")
	if d == nil || d.Origin() != "demo@0.1.0 demo/templates/deployment.yaml" || d.AliasPath != "demo" {
		t.Fatalf("deployment: %+v", d)
	}
	spec := d.Data["spec"].(map[string]any)
	if spec["replicas"] != int64(2) {
		t.Errorf("s.dep default must reach the chart: %v", spec["replicas"])
	}
	img := spec["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"]
	if img != "nginx:1.28" {
		t.Errorf("user values must reach the chart: %v", img)
	}
	if objectNamed(res, "Pod", "web-demo-demo-test") != nil || objectNamed(res, "ConfigMap", "web-demo-demo-goodbye") != nil {
		t.Error("test and post-delete hooks must be dropped")
	}
	s := objectNamed(res, "Secret", "web-demo-demo")
	sann := s.meta()["annotations"].(map[string]any)
	if sann[AnnotationGenerate] != `{"password":{"from":"chart"},"token":{"from":"chart"}}` || sann[AnnotationPrune] != "false" {
		t.Errorf("secret annotations: %v", sann)
	}
	if len(s.Generated["password"]) != 16 {
		t.Errorf("generated: %q", s.Generated)
	}
	if w := objectNamed(res, "Widget", "web-demo-demo"); w == nil || w.Namespace() != "prod" {
		t.Errorf("a custom resource of the chart's CRD must get the release namespace: %+v", w)
	}
	if !strings.HasPrefix(res.Notes, "demo 0.1.0 is installed as web-demo in prod") {
		t.Errorf("notes: %q", res.Notes)
	}
	var warned []string
	for _, w := range res.Warnings {
		if w.Stage == "helm" {
			warned = append(warned, w.Message)
		}
	}
	all := strings.Join(warned, "\n")
	for _, want := range []string{"post-delete hooks", "hook-failed", "extra.json"} {
		if !strings.Contains(all, want) {
			t.Errorf("want a warning about %s, got:\n%s", want, all)
		}
	}

	// The output never holds generated values.
	out, err := res.YAML(OutputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "password:") {
		t.Errorf("generated keys in the output:\n%s", out)
	}
}

func TestHelmDependencyTransformsAndFilter(t *testing.T) {
	dir, rs := helmTree(t, `
def main(ctx):
    d = ctx.deps.demo.render(values = {"sub": {"enabled": False}})
    return [d.filter(lambda o: o.kind != "Widget").map(lambda o: o)]
`, "load(\"@std//schema\", \"s\")\nschema = s.object()")
	ts, err := transform.Load([]byte(`- drop: {target: {source: demo, kind: Job}}`), dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Render(Request{Package: dir, Resolver: rs, Transforms: ts})
	if err != nil {
		t.Fatal(err)
	}
	if objectNamed(res, "Widget", "app-demo-demo") != nil || objectNamed(res, "ConfigMap", "app-demo-sub") != nil {
		t.Error("filter and subchart condition")
	}
	if pre := phaseByName(res, "demo-pre"); pre == nil || len(pre.Objects) != 1 || pre.Objects[0].Kind() != "ConfigMap" {
		t.Errorf("source: demo must select the chart's Jobs: %+v", pre)
	}
	if s := objectNamed(res, "Secret", "app-demo-demo"); s == nil || len(s.Generated) != 2 {
		t.Error("map() must keep generated values")
	}
}

func TestDirectChart(t *testing.T) {
	res, err := Render(Request{Package: demoChart, ReleaseName: "db", Namespace: "data"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Package.Metadata.Name != "demo" || phaseByName(res, "chart-pre") == nil {
		t.Fatalf("direct chart: %s %v", res.Package.Metadata.Name, res.Phases)
	}
	d := objectNamed(res, "Deployment", "db-demo")
	if d == nil || d.meta()["annotations"].(map[string]any)[AnnotationSource] != "chart@0.1.0" || d.AliasPath != "chart" {
		t.Fatalf("the chart is the wrapper's dependency %q: %+v", resolve.ChartAlias, d)
	}
	if !strings.HasPrefix(res.Notes, "demo 0.1.0 is installed as db in data") {
		t.Errorf("notes: %q", res.Notes)
	}
	res, err = Render(Request{Package: demoChart, ReleaseName: "db", Sets: []SetArg{{Arg: "replicas=4"}}})
	if err != nil {
		t.Fatal(err)
	}
	if r := objectNamed(res, "Deployment", "db-demo").Data["spec"].(map[string]any)["replicas"]; r != int64(4) {
		t.Errorf("replicas %v", r)
	}
	if _, err := Render(Request{Package: demoChart, Sets: []SetArg{{Arg: "replicas=-1"}}}); err == nil || !strings.Contains(err.Error(), "values.schema.json") {
		t.Errorf("schema: %v", err)
	}
}
