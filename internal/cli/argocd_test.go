package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestArgoCDRequest(t *testing.T) {
	repo := t.TempDir()
	app := filepath.Join(repo, "packages", "web")
	os.MkdirAll(app, 0o755)
	env := map[string]string{
		"ARGOCD_APP_NAME":        "shop",
		"ARGOCD_APP_NAMESPACE":   "web",
		"ARGOCD_APP_SOURCE_PATH": "packages/web",
		"KUBE_VERSION":           "v1.35.2+k3s1",
		"KUBE_API_VERSIONS":      "apps/v1, monitoring.coreos.com/v1/ServiceMonitor",
		"ARGOCD_APP_PARAMETERS": `[{"name":"values-files","array":["../../envs/prod.yaml"]},
			{"name":"set","map":{"b":"x,y","a":"1"}},{"name":"values","string":"replicas: 2\n"},
			{"name":"release-name","string":""}]`,
	}
	req, err := argoRequest(app, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if req.ReleaseName != "shop" || req.Namespace != "web" || req.KubeVersion != "1.35.2+k3s1" {
		t.Errorf("release/kube: %+v", req)
	}
	if !reflect.DeepEqual(req.APIVersions, []string{"apps/v1", "monitoring.coreos.com/v1/ServiceMonitor"}) {
		t.Errorf("apis: %v", req.APIVersions)
	}
	if len(req.ValuesFiles) != 1 || req.ValuesFiles[0] != filepath.Join(repo, "envs", "prod.yaml") {
		t.Errorf("values files: %v", req.ValuesFiles)
	}
	if len(req.Sets) != 2 || req.Sets[0].Arg != "a=1" || req.Sets[1].Arg != `b=x\,y` || len(req.Layers) != 1 {
		t.Errorf("sets: %+v layers: %d", req.Sets, len(req.Layers))
	}

	for params, want := range map[string]string{
		`[{"name":"values-files","array":["../../../etc/passwd"]}]`: "outside the repository",
		`[{"name":"values-files","array":["/etc/passwd"]}]`:         "must be relative",
		`[{"name":"colour","string":"x"}]`:                          `unknown plugin parameter "colour"`,
		`[{"name":"cluster-apis","string":"maybe"}]`:                "must be true or false",
	} {
		env["ARGOCD_APP_PARAMETERS"] = params
		if _, err := argoRequest(app, func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", params, err, want)
		}
	}
	os.WriteFile(filepath.Join(app, "policy.yaml"), []byte("apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI007: warn\n"), 0o644)
	env["ARGOCD_APP_PARAMETERS"] = `[{"name":"policy-file","string":"policy.yaml"}]`
	if req, err := argoRequest(app, func(k string) string { return env[k] }); err != nil || req.Policy == nil || req.Policy.Rules["PIRI007"] != "warn" {
		t.Errorf("policy-file: %v %+v", err, req.Policy)
	}
	env["ARGOCD_APP_PARAMETERS"] = `[{"name":"cluster-apis","string":"false"},{"name":"kube-version","string":"1.34"}]`
	req, err = argoRequest(app, func(k string) string { return env[k] })
	if err != nil || req.APIVersions != nil || req.KubeVersion != "1.34" {
		t.Errorf("cluster-apis=false: %v %+v", err, req)
	}
}

func TestArgoCDDiscoverAndGenerate(t *testing.T) {
	out, _, code := run(t, "argocd", "discover", "../../examples/webapp")
	if code != 0 || out != "piri.yaml\n" {
		t.Errorf("discover app: %q", out)
	}
	lib := filepath.Join(t.TempDir(), "lib")
	run(t, "init", "--library", lib)
	if out, _, _ := run(t, "argocd", "discover", lib); out != "" {
		t.Errorf("discover library: %q", out)
	}
	t.Setenv("ARGOCD_APP_NAME", "shop")
	t.Setenv("ARGOCD_APP_NAMESPACE", "web")
	t.Setenv("KUBE_VERSION", "v1.36.1")
	out, errOut, code := run(t, "argocd", "generate", "../../examples/webapp")
	if code != 0 || !strings.Contains(out, "namespace: web") || !strings.Contains(out, "name: shop-webapp") {
		t.Fatalf("generate (exit %d):\n%s\n%s", code, errOut, out)
	}
}
