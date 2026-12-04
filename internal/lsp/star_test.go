package lsp

import (
	"os"
	"path/filepath"
	"piri.dev/piri/pkg/stdlib"
	"strings"
	"testing"
)

func TestStarCompletion(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	header := `load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container")
`
	for _, tc := range []struct {
		name, text string
		want, not  []string
	}{
		{"constructor kwargs", header + "def f(ctx):\n    return Container(ima‸", []string{"image", "imagePullPolicy"}, []string{"apiVersion"}},
		{"constructor kwargs after others", header + "def f(ctx):\n    return Container(name = \"x\", ‸)", []string{"image", "ports"}, []string{"name"}},
		{"ctx", header + "def f(ctx):\n    return ctx.‸", []string{"values", "release", "package", "kube", "files", "deps"}, nil},
		{"ctx.release", header + "def f(ctx):\n    return ctx.release.n‸", []string{"name", "namespace"}, nil},
		{"values", header + "def f(ctx):\n    return ctx.values.‸", []string{"image", "replicas", "ingress", "get"}, nil},
		{"values via variable", header + "def f(ctx):\n    v = ctx.values\n    if v.image.‸", []string{"repository", "tag", "pullPolicy"}, []string{"replicas"}},
		{"dict keys", header + "def f(ctx):\n    return Deployment(spec = {\"‸\"})", []string{"replicas", "selector", "template"}, nil},
		{"dict keys without quote", header + "def f(ctx):\n    return Deployment(spec = {‸})", []string{"replicas"}, nil},
		{"nested dict keys", header + "def f(ctx):\n    return Deployment(spec = {\"template\": {\"spec\": {\"containers\": [{\"na‸", []string{"name", "image"}, nil},
		{"used dict keys", header + "def f(ctx):\n    return Deployment(metadata = {\"name\": \"x\", \"‸\"})", []string{"labels"}, []string{"name"}},
		{"assigned dict keys", header + "def f(ctx):\n    c = Container()\n    c.resources = {\"‸\"}", []string{"limits", "requests"}, nil},
		{"element dict keys", header + "def f(ctx):\n    c = Container()\n    c.ports[0] = {\"‸\"}", []string{"containerPort", "protocol"}, nil},
		{"appended dict keys", header + "def f(ctx):\n    c = Container()\n    c.ports.append({\"‸\"})", []string{"containerPort", "protocol"}, nil},
		{"path type", header + "def f(t: Deployment[\"spec.template\"]):\n    t.‸", []string{"metadata", "spec"}, nil},
		{"values path type", header + "def f(i: Values[\"image\"]):\n    i.‸", []string{"repository", "tag"}, []string{"replicas"}},
		{"typed attribute", header + "def f(ctx):\n    d = Deployment()\n    d.spec.template.‸", []string{"metadata", "spec"}, nil},
		{"typed list element", header + "def f(ctx):\n    d = Deployment()\n    for c in d.spec.template.spec.containers:\n        c.‸", []string{"image", "resources"}, nil},
		{"return type", header + "def g():\n    return Container(name = \"a\")\ndef f(ctx):\n    c = g()\n    c.‸", []string{"image"}, nil},
		{"load labels", "load(\"@std//‸\")", []string{"@std//names", "@std//schema", "@k8s//apps/v1", "//lib/redis.star"}, []string{"//lib/web.star"}},
		{"load symbols", "load(\"@k8s//apps/v1\", \"Dep‸\")", []string{"Deployment", "DeploymentSpec"}, nil},
		{"load std symbols", "load(\"@std//names\", \"‸\")", []string{"fullname", "dns_label"}, []string{"_MAX"}},
		{"load package symbols", "load(\"//lib/redis.star\", \"‸\")", []string{"redis", "REDIS_PORT"}, []string{"_PASSWORD_ENV"}},
		{"names", header + "def f(ctx):\n    x = 1\n    return ‸", []string{"x", "ctx", "Container", "struct", "json", "len", "f"}, nil},
		{"universe module", "x = json.‸", []string{"encode", "decode"}, nil},
		{"kube.has", "def f(ctx):\n    return ctx.kube.has(\"apps/v1/D‸\")", []string{"apps/v1/Deployment"}, nil},
		{"files", "def f(ctx):\n    return ctx.files.read(\"‸\")", []string{"files/webapp.toml"}, nil},
		{"string methods", "def f(ctx):\n    return ctx.release.name.‸", []string{"upper", "startswith"}, nil},
		{"std function kwargs", "load(\"@std//names\", \"fullname\")\ndef f(ctx):\n    return fullname(ctx, ‸)", []string{"suffix"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := c.complete(web, tc.text)
			wantLabels(t, items, tc.want...)
			noLabels(t, items, tc.not...)
		})
	}
}

func TestSchemaCompletion(t *testing.T) {
	c := newClient(t, nil)
	sch := example(t, "webapp/schema.star")
	for _, tc := range []struct {
		name, text string
		want, not  []string
	}{
		{"dsl", "load(\"@std//schema\", \"s\")\nschema = s.‸", []string{"object", "string", "k8s", "dep", "error"}, nil},
		{"dsl kwargs", "load(\"@std//schema\", \"s\")\nschema = s.object(x = s.string(‸))", []string{"doc", "format", "default", "optional"}, []string{"minimum"}},
		{"k8s module", "load(\"@std//schema\", \"s\")\nschema = s.object(x = s.k8s(\"core/‸\"))", []string{"core/v1"}, nil},
		{"k8s type", "load(\"@std//schema\", \"s\")\nschema = s.object(x = s.k8s(\"core/v1\", \"Res‸\"))", []string{"ResourceRequirements"}, nil},
		{"validate values", "load(\"@std//schema\", \"s\")\nschema = s.object()\ndef validate(v):\n    v.ingress.‸", []string{"enabled", "host"}, nil},
		{"schema loads", "load(\"‸\")", []string{"@std//schema", "@k8s//core/v1"}, []string{"//lib/redis.star"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := c.complete(sch, tc.text)
			wantLabels(t, items, tc.want...)
			noLabels(t, items, tc.not...)
		})
	}
}

func TestStarHover(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	src := readExample(t, "webapp/lib/web.star")
	at := func(needle string, delta int) string {
		i := strings.Index(src, needle)
		if i < 0 {
			t.Fatalf("%q not in web.star", needle)
		}
		return src[:i+delta] + "‸" + src[i+delta:]
	}
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"constructor", at("return Container(", 8), []string{"Container(**fields)", "@k8s//core/v1", "A single application container", "Required: `name`"}},
		{"kwarg", at("imagePullPolicy = v", 2), []string{"imagePullPolicy", "Always"}},
		{"values field", at("v.image.tag or", 9), []string{".image.tag", "Image tag. Empty means the package appVersion."}},
		{"ctx member", at("ctx.package.app_version", 14), []string{"app_version", "spec.appVersion"}},
		{"std function", at("fullname(ctx)\n", 2), []string{"def fullname(ctx: Ctx, suffix: str | None = None) -> str", "at most 63 characters"}},
		{"load label", at(`"@std//names"`, 3), []string{"Release-aware resource names"}},
		{"load symbol", at(`"ConfigMap", "Container"`, 15), []string{"Container(**fields)"}},
		{"dict key", at(`"mountPath": "/etc/webapp"`, 3), []string{"mountPath", "Path within the container"}},
		{"package def", at("def web_container", 6), []string{"def web_container(ctx: Ctx) -> Container"}},
		{"variable", at("tag = v.image.tag", 1), []string{"tag: string"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := c.hover(web, tc.text)
			for _, w := range tc.want {
				if !strings.Contains(h, w) {
					t.Errorf("hover lacks %q:\n%s", w, h)
				}
			}
		})
	}
}

func TestStarDefinition(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	src := readExample(t, "webapp/lib/web.star")
	schemaSrc := readExample(t, "webapp/schema.star")
	at := func(needle string, delta int) string {
		i := strings.Index(src, needle)
		if i < 0 {
			t.Fatalf("%q not in web.star", needle)
		}
		return src[:i+delta] + "‸" + src[i+delta:]
	}
	lineOf := func(text, needle string) int {
		i := strings.Index(text, needle)
		return strings.Count(text[:i], "\n")
	}
	for _, tc := range []struct {
		name, text string
		file       string
		line       int
	}{
		{"values field", at("v.image.tag or", 9), "schema.star", lineOf(schemaSrc, "tag = s.string(")},
		{"values object", at("v.image.tag or", 4), "schema.star", lineOf(schemaSrc, "image = s.object(")},
		{"loaded package symbol", at("redis_service_name(ctx), REDIS_PORT", 2), "redis.star", lineOf(readExample(t, "webapp/lib/redis.star"), "def redis_service_name")},
		{"load label", at(`"//lib/redis.star"`, 3), "redis.star", 0},
		{"std symbol", at("fullname(ctx)\n", 2), "names.star", -1},
		{"local", at(`"labels": labels},`, 11), "web.star", lineOf(src, "labels = standard_labels")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locs := c.definition(web, tc.text)
			if len(locs) != 1 {
				t.Fatalf("got %d locations", len(locs))
			}
			if !strings.HasSuffix(locs[0].URI, "/"+tc.file) {
				t.Errorf("uri = %s, want .../%s", locs[0].URI, tc.file)
			}
			if tc.line >= 0 && locs[0].Range.Start.Line != tc.line {
				t.Errorf("line = %d, want %d", locs[0].Range.Start.Line, tc.line)
			}
		})
	}
}

func TestDependenciesAndCRDs(t *testing.T) {
	c := newClient(t, nil)
	main := example(t, "podinfo/main.star")
	wantLabels(t, c.complete(main, "def f(ctx):\n    ctx.deps.‸"), "redis", "monitoring")
	wantLabels(t, c.complete(main, "def f(ctx):\n    ctx.deps.redis.render(values = {\"‸\"})"), "maxMemory", "service")
	wantLabels(t, c.complete(main, "load(\"@monitoring//‸\")"), "@monitoring//lib.star")
	wantLabels(t, c.complete(main, "load(\"@crd//‸\")"), "@crd//cert-manager.io/v1")

	cert := example(t, "podinfo/lib/certificate.star")
	head := "load(\"@crd//cert-manager.io/v1\", \"Certificate\")\n"
	wantLabels(t, c.complete(cert, head+"x = Certificate(spec = {\"‸\"})"), "secretName", "dnsNames", "issuerRef")
	wantLabels(t, c.complete(cert, head+"x = Certificate(metadata = {\"‸\"})"), "name", "labels")
	wantLabels(t, c.complete(cert, head+"Ref = Certificate.type(\"spec.‸\")"), "spec.issuerRef")
	wantLabels(t, c.complete(cert, head+"Ref = Certificate.type(\"spec.issuerRef\")\nx = Ref(‸)"), "name", "kind", "group")
	h := c.hover(cert, head+"x = Certificate(spec = {\"secret‸Name\": \"x\"})")
	if !strings.Contains(h, "Name of the Secret resource that will be automatically created") {
		t.Errorf("CRD field hover:\n%s", h)
	}
	locs := c.definition(cert, head+"x = Certif‸icate()")
	if len(locs) != 1 || !strings.HasSuffix(locs[0].URI, "/crds/certificates.cert-manager.io.yaml") {
		t.Errorf("CRD definition = %+v", locs)
	}
	// The dependency's library file.
	locs = c.definition(main, "load(\"@monitoring\", \"missing_api_‸warning\")")
	if len(locs) != 1 || !strings.HasSuffix(locs[0].URI, "/monitoring/lib.star") {
		t.Errorf("dependency definition = %+v", locs)
	}
}

func TestStarDiagnostics(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/lib/new.star")
	c.open(file, "def f(ctx):\n    return undefined_name\n")
	ds := c.diagnostics(file)
	if len(ds) != 1 || !strings.Contains(ds[0].Message, "undefined: undefined_name") || ds[0].Range.Start.Line != 1 {
		t.Errorf("diagnostics: %+v", ds)
	}
	c.open(file, "def f(ctx):\n    return ctx.(\n")
	ds = c.diagnostics(file)
	if len(ds) != 1 || ds[0].Severity != severityError {
		t.Errorf("syntax error diagnostics: %+v", ds)
	}
	c.open(file, "load(\"@std//names\", \"fullname\")\ndef f(ctx):\n    return fullname(ctx) + json.encode(1) + __piri_at\n")
	if ds := c.diagnostics(file); len(ds) != 0 {
		t.Errorf("valid file has diagnostics: %+v", ds)
	}
}

// Lint findings are published to the files they are about.
func TestLintDiagnostics(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"piri.yaml":   "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: demo\n  version: 0.1.0\nspec:\n  type: application\n",
		"README.md":   "# demo\n",
		"schema.star": "load(\"@std//schema\", \"s\")\n\nschema = s.object(\n    replicas = s.int(default = 1),\n)\n",
		"main.star":   "load(\"@k8s//core/v1\", \"ConfigMap\")\n\ndef main(ctx):\n    return [ConfigMap(metadata = {\"name\": \"x\"}, data = {\"n\": ctx.values.replicas})]\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := newClient(t, func(s *Server) { s.lintOff, s.lintSync = false, true })
	main := filepath.Join(dir, "main.star")
	c.open(main, files["main.star"])
	ds := c.diagnostics(main)
	if len(ds) == 0 || !strings.Contains(ds[0].Message, "want string") || ds[0].Range.Start.Line != 3 || ds[0].Source != "piri lint" {
		t.Fatalf("diagnostics: %+v", ds)
	}
	// Fixed and saved: the finding goes away.
	fixed := strings.Replace(files["main.star"], "ctx.values.replicas", "str(ctx.values.replicas)", 1)
	if err := os.WriteFile(main, []byte(fixed), 0o644); err != nil {
		t.Fatal(err)
	}
	c.notify("textDocument/didChange", map[string]any{"textDocument": map[string]any{"uri": pathToURI(main), "version": 2}, "contentChanges": []map[string]any{{"text": fixed}}})
	c.notify("textDocument/didSave", map[string]any{"textDocument": map[string]any{"uri": pathToURI(main)}})
	if ds := c.diagnostics(main); len(ds) != 0 {
		t.Errorf("after the fix: %+v", ds)
	}
}

// Types come from the checker: annotated parameters and results, and the
// types it infers for variables, also in unannotated code.
func TestCheckerTypes(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/lib/new.star")
	head := "load(\"@k8s//core/v1\", \"Container\")\n"
	wantLabels(t, c.complete(file, head+"def f(c: Container):\n    c.‸"), "image", "ports")
	wantLabels(t, c.complete(file, head+"def f():\n    x = Container(name = \"a\")\n    x.‸"), "image", "ports")
	wantLabels(t, c.complete(file, head+"def mk() -> Container:\n    return {}\n\ndef f():\n    mk().‸"), "image", "ports")
	wantLabels(t, c.complete(file, "def f(v: Values):\n    v.‸"), "image", "replicas", "ingress")
	wantLabels(t, c.complete(file, "def f(v: Values):\n    v.image.‸"), "repository", "tag")
	if h := c.hover(file, head+"def f(c‸: Container):\n    pass\n"); !strings.Contains(h, "Container") {
		t.Errorf("hover of an annotated parameter:\n%s", h)
	}
	if h := c.hover(file, "x = yaml.enc‸ode(1)\n"); !strings.Contains(h, "yaml.encode(x, /) -> str") || !strings.Contains(h, "canonical YAML") {
		t.Errorf("hover of a built-in:\n%s", h)
	}
}

// Type errors are reported while typing, as piri reports them.
func TestLiveTypeErrors(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/lib/new.star")
	c.open(file, "load(\"@k8s//core/v1\", \"Container\")\n\ndef f(ctx):\n    if False:\n        return Container(imagee = \"x\")\n    return None\n")
	ds := c.diagnostics(file)
	if len(ds) != 1 || !strings.Contains(ds[0].Message, "unexpected keyword argument: imagee") || ds[0].Range.Start.Line != 4 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	if !strings.Contains(ds[0].Message, `did you mean "image"?`) {
		t.Errorf("no hint: %s", ds[0].Message)
	}
	c.open(file, "def f(n: int) -> str:\n    return n\n")
	if ds := c.diagnostics(file); len(ds) != 1 || !strings.Contains(ds[0].Message, "f() declares return type 'str' but may return 'int'") {
		t.Errorf("diagnostics: %+v", ds)
	}
}

// Every @std module (annotated, so parsed with piri's dialect) has a doc.
func TestStdDocs(t *testing.T) {
	for _, name := range stdlib.Names() {
		if stdDoc(name) == "" {
			t.Errorf("@std//%s has no doc", name)
		}
	}
}

// A Kubernetes field shows what it accepts where a value is given, and
// its type where it is read.
func TestFieldTypeHover(t *testing.T) {
	c := newClient(t, nil)
	path := example(t, "cert-manager/lib/controller.star")
	src := readExample(t, "cert-manager/lib/controller.star") + `
def _probe(c: Container) -> None:
    p = c.livenessProbe
    c.livenessProbe = None
    c["livenessProbe"] = p
`
	at := func(needle string, delta int) string {
		i := strings.Index(src, needle)
		if i < 0 {
			t.Fatalf("%q not in controller.star", needle)
		}
		return src[:i+delta] + "‸" + src[i+delta:]
	}
	accepts := "(field) livenessProbe: Probe | Mapping[str, Any] | None\n```"
	for _, tc := range []struct {
		name, text string
		want, not  []string
	}{
		{"kwarg", at("livenessProbe = (", 3), []string{accepts}, []string{"on assignment"}},
		{"dict key", at(`"containerPort": METRICS_PORT`, 3), []string{"(field) containerPort: int | None\n```"}, nil},
		{"read", at("p = c.livenessProbe", 8), []string{"(field) livenessProbe: Probe\n```", "Accepts `Probe | Mapping[str, Any] | None` on assignment."}, nil},
		{"assigned", at("c.livenessProbe = None", 4), []string{accepts}, []string{"on assignment"}},
		{"assigned by key", at(`c["livenessProbe"]`, 5), []string{accepts}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := c.hover(path, tc.text)
			for _, w := range tc.want {
				if !strings.Contains(h, w) {
					t.Errorf("hover lacks %q:\n%s", w, h)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(h, w) {
					t.Errorf("hover has %q:\n%s", w, h)
				}
			}
		})
	}
	// Completion details: keyword arguments accept, attributes read.
	detail := func(text, label string) string {
		for _, it := range c.complete(path, text) {
			if it.Label == label {
				return it.Detail
			}
		}
		t.Fatalf("no %s", label)
		return ""
	}
	if d := detail(at("        livenessProbe = (", 8), "livenessProbe"); d != "Probe | Mapping[str, Any] | None" {
		t.Errorf("kwarg detail %q", d)
	}
	if d := detail(at("p = c.livenessProbe", 6), "livenessProbe"); d != "Probe" {
		t.Errorf("attribute detail %q", d)
	}
	if d := detail(at("p = c.livenessProbe", 6), "name"); d != "str (required)" {
		t.Errorf("required attribute detail %q", d)
	}
}

// CRD fields name their anonymous schemas as annotations do.
func TestCRDFieldTypeHover(t *testing.T) {
	c := newClient(t, nil)
	path := example(t, "monitoring/lib.star")
	src := readExample(t, "monitoring/lib.star")
	i := strings.Index(src, `"endpoints": [endpoint]`) + 3
	want := "(field) endpoints: Sequence[ServiceMonitor[\"spec.endpoints[]\"] | Mapping[str, Any]] | None"
	if h := c.hover(path, src[:i]+"‸"+src[i:]); !strings.Contains(h, want) {
		t.Errorf("hover lacks %q:\n%s", want, h)
	}
}
