package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/client-go/rest"
)

type fakeAPI struct {
	aggregated bool
	widgets    atomic.Bool // whether the Widget CRD is served
	requests   atomic.Int32
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests.Add(1)
	agg := f.aggregated && strings.Contains(r.Header.Get("Accept"), "as=APIGroupDiscoveryList")
	write := func(ct string, v any) {
		w.Header().Set("Content-Type", ct)
		json.NewEncoder(w).Encode(v)
	}
	const aggCT = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
	res := func(name, kind, scope string) map[string]any {
		return map[string]any{"resource": name, "scope": scope, "responseKind": map[string]any{"kind": kind}}
	}
	switch r.URL.Path {
	case "/version":
		write("application/json", map[string]any{"gitVersion": "v1.36.2", "major": "1", "minor": "36"})
	case "/api":
		if agg {
			write(aggCT, map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": ""}, "versions": []any{
				map[string]any{"version": "v1", "resources": []any{res("pods", "Pod", "Namespaced"), res("namespaces", "Namespace", "Cluster")}},
			}}}})
			return
		}
		write("application/json", map[string]any{"versions": []string{"v1"}})
	case "/apis":
		if agg {
			items := []any{
				map[string]any{"metadata": map[string]any{"name": "apps"}, "versions": []any{
					map[string]any{"version": "v1", "resources": []any{res("deployments", "Deployment", "Namespaced")}},
				}},
				map[string]any{"metadata": map[string]any{"name": "metrics.k8s.io"}, "versions": []any{
					map[string]any{"version": "v1beta1", "freshness": "Stale"},
				}},
			}
			if f.widgets.Load() {
				items = append(items, map[string]any{"metadata": map[string]any{"name": "example.com"}, "versions": []any{
					map[string]any{"version": "v1", "resources": []any{res("widgets", "Widget", "Namespaced")}},
				}})
			}
			write(aggCT, map[string]any{"items": items})
			return
		}
		write("application/json", map[string]any{"groups": []any{
			map[string]any{"name": "apps", "versions": []any{map[string]any{"groupVersion": "apps/v1", "version": "v1"}}},
			map[string]any{"name": "metrics.k8s.io", "versions": []any{map[string]any{"groupVersion": "metrics.k8s.io/v1beta1", "version": "v1beta1"}}},
		}})
	case "/api/v1":
		write("application/json", map[string]any{"groupVersion": "v1", "resources": []any{
			map[string]any{"name": "pods", "kind": "Pod", "namespaced": true},
			map[string]any{"name": "pods/log", "kind": "Pod", "namespaced": true},
			map[string]any{"name": "namespaces", "kind": "Namespace"},
		}})
	case "/apis/apps/v1":
		write("application/json", map[string]any{"groupVersion": "apps/v1", "resources": []any{map[string]any{"name": "deployments", "kind": "Deployment", "namespaced": true}}})
	case "/apis/metrics.k8s.io/v1beta1":
		w.WriteHeader(http.StatusServiceUnavailable)
		write("application/json", map[string]any{"kind": "Status", "message": "the server is currently unable to handle the request"})
	default:
		http.NotFound(w, r)
	}
}

func TestDiscovery(t *testing.T) {
	for _, agg := range []bool{true, false} {
		api := &fakeAPI{aggregated: agg}
		srv := httptest.NewServer(api)
		c, err := New(Options{Config: &rest.Config{Host: srv.URL}})
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		d, err := c.DiscoverProfile(ctx)
		if err != nil {
			t.Fatalf("aggregated=%v: %v", agg, err)
		}
		var got []string
		for _, r := range d.File.APIResources {
			got = append(got, r.APIVersion+"/"+r.Kind)
		}
		if strings.Join(got, " ") != "apps/v1/Deployment v1/Namespace v1/Pod" || d.File.KubeVersion != "1.36.2" {
			t.Errorf("aggregated=%v: profile %v %s", agg, got, d.File.KubeVersion)
		}
		if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "metrics.k8s.io/v1beta1") {
			t.Errorf("aggregated=%v: warnings %v", agg, d.Warnings)
		}
		n := api.requests.Load()
		m, err := c.Mapping(ctx, "v1", "Namespace")
		if err != nil || m.Resource != "namespaces" || m.Namespaced {
			t.Errorf("aggregated=%v: mapping %+v %v", agg, m, err)
		}
		if api.requests.Load() != n {
			t.Errorf("aggregated=%v: the profile's discovery should seed the mapper", agg)
		}
		srv.Close()
	}
}

func TestMappingRefreshesOnMiss(t *testing.T) {
	api := &fakeAPI{aggregated: true}
	srv := httptest.NewServer(api)
	defer srv.Close()
	c, err := New(Options{Config: &rest.Config{Host: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.Mapping(ctx, "apps/v1", "Deployment"); err != nil {
		t.Fatal(err)
	}
	n := api.requests.Load()
	if _, err := c.Mapping(ctx, "apps/v1", "Deployment"); err != nil || api.requests.Load() != n {
		t.Fatalf("a hit shouldn't rediscover (%v)", err)
	}
	_, err = c.Mapping(ctx, "example.com/v1", "Widget")
	if !IsNoMatch(err) {
		t.Fatalf("want a no-match error, got %v", err)
	}
	api.widgets.Store(true) // the CRD got installed
	ri, namespaced, err := c.Resource(ctx, "example.com/v1", "Widget", "ns")
	if err != nil || ri == nil || !namespaced {
		t.Fatalf("after the CRD appeared: %v", err)
	}
}
