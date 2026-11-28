package helmcompat

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"piri.dev/piri/pkg/cache"
	"piri.dev/piri/pkg/registry"
)

func demo(t *testing.T) *Chart {
	t.Helper()
	ch, err := LoadPath("testdata/demo")
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func render(t *testing.T, ch *Chart, in Input) *Result {
	t.Helper()
	if in.ReleaseName == "" {
		in.ReleaseName = "rel"
	}
	if in.Namespace == "" {
		in.Namespace = "ns"
	}
	if in.KubeVersion == "" {
		in.KubeVersion = "1.37.0"
	}
	if in.APIVersions == nil {
		in.APIVersions = []string{"v1", "apps/v1", "batch/v1"}
	}
	res, err := ch.Render(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func find(res *Result, kind, name string) *Object {
	for _, o := range res.Objects {
		md, _ := o.Data["metadata"].(map[string]any)
		if o.Data["kind"] == kind && md["name"] == name {
			return o
		}
	}
	return nil
}

func TestLoad(t *testing.T) {
	ch := demo(t)
	if ch.Name != "demo" || ch.Version != "0.1.0" || ch.AppVersion != "1.0" || ch.KubeVersion != ">= 1.30.0-0" {
		t.Fatalf("metadata: %+v", ch)
	}
	if ch.Digest != "" {
		t.Errorf("a chart directory has no digest, got %s", ch.Digest)
	}
	if len(ch.CRDFiles) != 1 || ch.CRDFiles[0].Name != "crds/widgets.yaml" {
		t.Errorf("CRD files: %+v", ch.CRDFiles)
	}
	if len(ch.Dependencies) != 1 || ch.Dependencies[0] != "sub" || len(ch.MissingDependencies) != 0 {
		t.Errorf("dependencies %v, missing %v", ch.Dependencies, ch.MissingDependencies)
	}
	arch, err := Load(ch.Archive)
	if err != nil || arch.Digest == "" || arch.Name != "demo" {
		t.Fatalf("Load(archive): %v %+v", err, arch)
	}
}

func TestRender(t *testing.T) {
	ch := demo(t)
	res := render(t, ch, Input{})
	if want := "demo 0.1.0 is installed as rel in ns on Kubernetes v1.37.0.\n"; res.Notes != want {
		t.Errorf("notes %q, want %q", res.Notes, want)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "https://example.com/schemas/extra.json") {
		t.Errorf("want one warning about the remote $ref, got %q", res.Warnings)
	}
	d := find(res, "Deployment", "rel-demo")
	if d == nil {
		t.Fatal("no Deployment")
	}
	md := d.Data["metadata"].(map[string]any)
	if md["labels"].(map[string]any)["app.kubernetes.io/managed-by"] != "Helm" {
		t.Errorf(".Release.Service must be Helm: %v", md["labels"])
	}
	if r := d.Data["spec"].(map[string]any)["replicas"]; r != int64(1) {
		t.Errorf("replicas %#v, want int64 1", r)
	}
	if d.Template != "demo/templates/deployment.yaml" || d.Hook != nil || d.CRD {
		t.Errorf("deployment origin: %+v", d)
	}
	if c := find(res, "CustomResourceDefinition", "widgets.example.com"); c == nil || !c.CRD || c.Template != "demo/crds/widgets.yaml" {
		t.Errorf("CRD: %+v", c)
	}
	if find(res, "ConfigMap", "rel-sub") == nil {
		t.Error("subchart not rendered")
	}
	j := find(res, "Job", "rel-demo-migrate")
	if j == nil || j.Hook == nil || j.Hook.Weight != -5 || strings.Join(j.Hook.Events, ",") != "pre-install,pre-upgrade" ||
		strings.Join(j.Hook.DeletePolicies, ",") != "before-hook-creation,hook-succeeded" {
		t.Errorf("hook: %+v", j)
	}
	for _, name := range []string{"rel-demo-test", "rel-demo-goodbye", "rel-demo-cleanup", "rel-demo-smoke"} {
		if o := find(res, "Pod", name); o == nil && find(res, "ConfigMap", name) == nil && find(res, "Job", name) == nil {
			t.Errorf("hook %s missing", name)
		}
	}
	if find(res, "ServiceMonitor", "rel-demo") != nil {
		t.Error("ServiceMonitor rendered without the API")
	}
}

func TestGeneratedSecretKeys(t *testing.T) {
	res := render(t, demo(t), Input{})
	s := find(res, "Secret", "rel-demo")
	if s == nil {
		t.Fatal("no Secret")
	}
	data := s.Data["data"].(map[string]any)
	if _, ok := data["password"]; ok {
		t.Errorf("random data.password must be removed: %v", data)
	}
	if data["user"] != base64.StdEncoding.EncodeToString([]byte("admin")) {
		t.Errorf("deterministic key must stay: %v", data)
	}
	if _, ok := s.Data["stringData"].(map[string]any)["token"]; ok {
		t.Error("random stringData.token must be removed")
	}
	if len(s.Generated["password"]) != 16 || len(s.Generated["token"]) != 24 || len(s.Generated) != 2 {
		t.Errorf("generated: %q", s.Generated)
	}
}

func TestValues(t *testing.T) {
	ch := demo(t)
	res := render(t, ch, Input{Values: map[string]any{
		"replicas": 3,
		"labels":   map[string]any{"team": nil, "extra": "x"},
		"sub":      map[string]any{"enabled": false},
	}})
	d := find(res, "Deployment", "rel-demo")
	if r := d.Data["spec"].(map[string]any)["replicas"]; r != int64(3) {
		t.Errorf("replicas %v", r)
	}
	labels := d.Data["metadata"].(map[string]any)["labels"].(map[string]any)
	if _, ok := labels["team"]; ok || labels["tier"] != "web" || labels["extra"] != "x" {
		t.Errorf("null must delete a default and others merge: %v", labels)
	}
	if find(res, "ConfigMap", "rel-sub") != nil {
		t.Error("sub.enabled=false must disable the subchart")
	}

	res = render(t, ch, Input{Values: map[string]any{"global": map[string]any{"color": "blue"}}})
	if cm := find(res, "ConfigMap", "rel-sub"); cm.Data["data"].(map[string]any)["global"] != "blue" {
		t.Errorf("globals must reach subcharts: %v", cm.Data["data"])
	}

	_, err := ch.Render(context.Background(), Input{ReleaseName: "rel", Namespace: "ns", KubeVersion: "1.37.0", Values: map[string]any{"replicas": -1}})
	if err == nil || !strings.Contains(err.Error(), "values.schema.json") || !strings.Contains(err.Error(), "replicas") {
		t.Errorf("schema violation: %v", err)
	}
	// Open objects, as in Helm: unknown keys are fine.
	render(t, ch, Input{Values: map[string]any{"unknown": true}})
}

func TestNondeterministicValues(t *testing.T) {
	ch := demo(t)
	in := Input{ReleaseName: "rel", Namespace: "ns", KubeVersion: "1.37.0", Values: map[string]any{"random": map[string]any{"annotation": true}}}
	_, err := ch.Render(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), `Deployment rel-demo .metadata.annotations.nonce`) || !strings.Contains(err.Error(), "allowNondeterministic") {
		t.Fatalf("want a non-determinism error naming the path, got %v", err)
	}
	in.AllowNondeterministic = true
	res := render(t, ch, in)
	var found bool
	for _, w := range res.Warnings {
		found = found || strings.Contains(w, "keeping the first render")
	}
	if !found {
		t.Errorf("want a warning, got %q", res.Warnings)
	}
}

func TestHistoryAndLookupWarnings(t *testing.T) {
	res := render(t, demo(t), Input{Values: map[string]any{"revision": true, "lookup": true}})
	var rev, look bool
	for _, w := range res.Warnings {
		rev = rev || (strings.Contains(w, ".Release.Revision") && strings.Contains(w, ".metadata.annotations.revision"))
		look = look || strings.Contains(w, "calls lookup")
	}
	if !rev || !look {
		t.Errorf("warnings: %q", res.Warnings)
	}
}

func TestCapabilities(t *testing.T) {
	ch := demo(t)
	res := render(t, ch, Input{Values: map[string]any{"monitoring": true}, APIVersions: []string{"v1", "apps/v1", "monitoring.coreos.com/v1", "monitoring.coreos.com/v1/ServiceMonitor"}})
	if find(res, "ServiceMonitor", "rel-demo") == nil {
		t.Error("ServiceMonitor missing with the API")
	}
	_, err := ch.Render(context.Background(), Input{ReleaseName: "rel", Namespace: "ns", KubeVersion: "1.29.0"})
	if err == nil || !strings.Contains(err.Error(), "requires Kubernetes >= 1.30.0-0") {
		t.Errorf("kubeVersion: %v", err)
	}
	if _, err := ch.Render(context.Background(), Input{ReleaseName: "rel", Namespace: "ns", KubeVersion: "1.29.0", SkipKubeVersionCheck: true}); err != nil {
		t.Error(err)
	}
}

func TestRenderIsMemoizedAndCopied(t *testing.T) {
	ch := demo(t)
	a := render(t, ch, Input{ReleaseName: "memo"})
	a.Objects[0].Data["kind"] = "Changed"
	b := render(t, ch, Input{ReleaseName: "memo"})
	if b.Objects[0].Data["kind"] == "Changed" {
		t.Error("memoized results must be copies")
	}
	s1, s2 := find(a, "Secret", "memo-demo"), find(b, "Secret", "memo-demo")
	if string(s1.Generated["password"]) != string(s2.Generated["password"]) {
		t.Error("a memoized render keeps its generated values")
	}
}

func TestParseRepoRef(t *testing.T) {
	for in, want := range map[string]string{
		"https://charts.example.com/x":            "https://charts.example.com x ",
		"https://charts.example.com/sub/path/x:1": "https://charts.example.com/sub/path x 1",
		"http://localhost:8080/x:1.2.3":           "http://localhost:8080 x 1.2.3",
	} {
		src, v, ok := ParseRepoRef(in)
		if got := src.Repo + " " + src.Chart + " " + v; !ok || got != want {
			t.Errorf("%s: got %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"./x", "oci://x/y", "https://host"} {
		if _, _, ok := ParseRepoRef(bad); ok {
			t.Errorf("%s: want not a repo ref", bad)
		}
	}
}

// chartRepo serves a classic chart repository with the demo chart.
func chartRepo(t *testing.T, ch *Chart, relative bool) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	url := "demo-0.1.0.tgz"
	if !relative {
		url = srv.URL + "/files/demo-0.1.0.tgz"
	}
	digest := strings.TrimPrefix(cacheDigest(ch.Archive), "sha256:")
	mux.HandleFunc("/repo/index.yaml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  demo:\n" +
			"  - {name: demo, version: 0.2.0-rc.1, urls: [nope.tgz]}\n" +
			"  - {name: demo, version: 0.1.0, digest: " + digest + ", urls: [" + url + "]}\n" +
			"  - {name: demo, version: 0.0.9, urls: [nope.tgz]}\n"))
	})
	serve := func(w http.ResponseWriter, r *http.Request) { hits.Add(1); _, _ = w.Write(ch.Archive) }
	mux.HandleFunc("/repo/demo-0.1.0.tgz", serve)
	mux.HandleFunc("/files/demo-0.1.0.tgz", serve)
	return srv, &hits
}

func TestFetchFromChartRepository(t *testing.T) {
	ch := demo(t)
	for _, relative := range []bool{true, false} {
		srv, hits := chartRepo(t, ch, relative)
		store, err := registry.NewStore(t.TempDir(), registry.Options{})
		if err != nil {
			t.Fatal(err)
		}
		f := &Fetcher{Store: store}
		src := Source{Repo: srv.URL + "/repo", Chart: "demo"}
		got, pin, err := f.Resolve(context.Background(), src, "0.x")
		if err != nil {
			t.Fatal(err)
		}
		if pin.Version != "0.1.0" || pin.Digest != cacheDigest(ch.Archive) || got.Name != "demo" || pin.Ref != srv.URL+"/repo/demo:0.1.0" {
			t.Errorf("pin %+v", pin)
		}
		// From the cache, without the network.
		srv.Close()
		if _, err := f.Fetch(context.Background(), src, "0.1.0", pin.Digest); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Errorf("downloads: %d", hits.Load())
		}
		if _, err := f.Fetch(context.Background(), src, "0.1.0", "sha256:"+strings.Repeat("0", 64)); err == nil {
			t.Error("a digest that isn't cached must be fetched and checked")
		}
	}
	srv, _ := chartRepo(t, ch, true)
	store, _ := registry.NewStore(t.TempDir(), registry.Options{})
	f := &Fetcher{Store: store}
	if _, _, err := f.Resolve(context.Background(), Source{Repo: srv.URL + "/repo", Chart: "demo"}, "0.2.0-rc.1"); err == nil {
		t.Error("a broken pre-release must fail")
	}
	if _, _, err := f.Resolve(context.Background(), Source{Repo: srv.URL + "/repo", Chart: "nope"}, "1.x"); err == nil || !strings.Contains(err.Error(), `no chart "nope"`) {
		t.Errorf("missing chart: %v", err)
	}
}

func cacheDigest(b []byte) string { return cache.Digest(b) }
