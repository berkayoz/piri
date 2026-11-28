package helmcompat_test

import (
	"context"
	"strings"
	"testing"

	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/helmcompat/helmtest"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/registry/registrytest"
)

func TestFetchFromOCI(t *testing.T) {
	ch, err := helmcompat.LoadPath("testdata/demo")
	if err != nil {
		t.Fatal(err)
	}
	ch, _ = helmcompat.Load(ch.Archive)
	host := registrytest.Start(t)
	opts := registry.Options{PlainHTTP: []string{host}}
	client, err := registry.NewClient(opts)
	if err != nil {
		t.Fatal(err)
	}
	md := helmtest.PushOCI(t, client, "oci://"+host+"/charts", ch)
	store, err := registry.NewStore(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	f := &helmcompat.Fetcher{Store: store}
	src := helmcompat.Source{Repo: "oci://" + host + "/charts", Chart: "demo"}
	for _, c := range []string{"0.1.0", "^0.1"} {
		got, pin, err := f.Resolve(context.Background(), src, c)
		if err != nil {
			t.Fatal(err)
		}
		if pin.Digest != md || pin.Version != "0.1.0" || got.Digest != ch.Digest || !strings.HasSuffix(pin.Ref, "/charts/demo:0.1.0@"+md) {
			t.Errorf("%s: pin %+v", c, pin)
		}
	}
	got, err := f.Fetch(context.Background(), src, "0.1.0", md)
	if err != nil || got.Name != "demo" {
		t.Fatalf("Fetch: %v", err)
	}
	if _, err := f.Fetch(context.Background(), helmcompat.Source{Repo: src.Repo, Chart: "other"}, "0.1.0", md); err == nil {
		t.Error("a chart with another name must fail")
	}
	// A piri reference to a chart says what it is.
	r, _ := registry.ParseRef(src.Ref() + "@" + md)
	if _, err := store.Package(context.Background(), r); err == nil || !strings.Contains(err.Error(), "is a Helm chart") {
		t.Errorf("Package on a chart: %v", err)
	}
}
