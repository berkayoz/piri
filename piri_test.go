package piri_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piri.dev/piri"
	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/registry/registrytest"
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

func TestRendererOCI(t *testing.T) {
	ctx := context.Background()
	host := registrytest.Start(t)
	pkg, err := pkgsrc.Open("examples/webapp")
	if err != nil {
		t.Fatal(err)
	}
	a, err := archive.Build(pkg, archive.Options{})
	pkg.Close()
	if err != nil {
		t.Fatal(err)
	}
	man, _ := os.ReadFile("examples/webapp/piri.yaml")
	art, err := registry.Build(registry.Input{Archive: a, ManifestYAML: man})
	if err != nil {
		t.Fatal(err)
	}
	s, err := registry.NewStore(t.TempDir(), registry.Options{PlainHTTP: []string{host}, ConfigFile: filepath.Join(t.TempDir(), "c.json")})
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := registry.ParseRef("oci://" + host + "/acme/webapp:0.1.0")
	if _, _, err := s.Push(ctx, ref, art, false); err != nil {
		t.Fatal(err)
	}

	opts := []piri.Option{piri.WithCache(t.TempDir()), piri.WithPlainHTTP(host), piri.WithRegistryConfig(filepath.Join(t.TempDir(), "c.json"))}
	r := piri.NewRenderer(opts...)
	local, err := piri.NewRenderer().Render(ctx, piri.RenderRequest{Package: "examples/webapp"})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []piri.RenderRequest{
		{Package: "oci://" + host + "/acme/webapp:0.1.0"},
		{Package: "oci://" + host + "/acme/webapp", Version: "^0.1"},
	} {
		res, err := r.Render(ctx, req)
		if err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
		a, _ := res.YAML(piri.OutputOptions{})
		b, _ := local.YAML(piri.OutputOptions{})
		if a != b {
			t.Fatalf("%+v: output differs from the local render", req)
		}
	}

	// A verifier sees the pinned reference and can reject the package.
	errUnsigned := errors.New("no signature")
	var got string
	strict := piri.NewRenderer(append(opts, piri.WithVerifier(func(_ context.Context, ref string) error {
		got = ref
		return errUnsigned
	}))...)
	if _, err := strict.Render(ctx, piri.RenderRequest{Package: "oci://" + host + "/acme/webapp:0.1.0"}); !errors.Is(err, errUnsigned) {
		t.Fatalf("rejected package rendered: %v", err)
	}
	if !strings.HasPrefix(got, host+"/acme/webapp@sha256:") {
		t.Fatalf("verifier got %q", got)
	}
}
