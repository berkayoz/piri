package piri_test

import (
	"context"
	"strings"
	"testing"

	"piri.dev/piri"
)

func TestRendererLibraryAPI(t *testing.T) {
	r := piri.NewRenderer(piri.WithKubeVersion("1.34"))
	req := piri.RenderRequest{
		Package: "examples/webapp",
		Values:  []piri.ValuesSource{piri.Values(map[string]any{"replicas": 3}), piri.Set("ingress.enabled=true,ingress.host=shop.example.com")},
		Release: piri.ReleaseInfo{Name: "shop", Namespace: "web"},
	}
	res, err := r.Render(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := res.YAML(piri.OutputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "replicas: 3") || !strings.Contains(out, "host: shop.example.com") || !strings.Contains(out, "namespace: web") {
		t.Errorf("unexpected output:\n%s", out)
	}
	again, _ := r.Render(context.Background(), req)
	if !strings.HasPrefix(res.InputDigest, "sha256:") || again.InputDigest != res.InputDigest {
		t.Errorf("digest not stable: %s vs %s", res.InputDigest, again.InputDigest)
	}
	req.Values = append(req.Values, piri.Set("replicas=4"))
	if other, _ := r.Render(context.Background(), req); other.InputDigest == res.InputDigest {
		t.Error("digest should change with values")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Render(ctx, req); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("cancelled render: %v", err)
	}
	if _, err := r.Render(context.Background(), piri.RenderRequest{Package: "oci://ghcr.io/x/y:1"}); err == nil {
		t.Error("OCI refs should be rejected for now")
	}
}
