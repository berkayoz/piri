package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
)

// Discovery is done here rather than with client-go's discovery package,
// which imports client-go/kubernetes/scheme and with it every built-in Go
// API type (about 14 MB of binary). piri's types come from the OpenAPI
// bundles (docs/02, M0-A1); the cluster client only needs kinds, resource
// names and scopes.

// APIResource is one resource a cluster serves (subresources excluded).
type APIResource struct {
	GroupVersion schema.GroupVersion
	Kind         string
	// Resource is the plural resource name used in URLs.
	Resource   string
	Namespaced bool
}

// GVK returns the resource's group, version and kind.
func (r APIResource) GVK() schema.GroupVersionKind { return r.GroupVersion.WithKind(r.Kind) }

// GVR returns the resource's group, version and resource.
func (r APIResource) GVR() schema.GroupVersionResource {
	return r.GroupVersion.WithResource(r.Resource)
}

// APIResources is the result of discovery.
type APIResources struct {
	Resources []APIResource
	// Failed are group versions whose discovery failed or is stale (an
	// aggregated API that is down, for example); their kinds are missing.
	Failed map[string]string
}

const (
	aggregatedAccept = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
	maxDiscovery     = 64 << 20
)

// discoverer makes discovery requests with the client's credentials.
type discoverer struct {
	http *http.Client
	base *url.URL
}

func (d *discoverer) get(ctx context.Context, p, accept string, out any) (contentType string, err error) {
	u := *d.base
	u.Path = path.Join(u.Path, p)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", accept)
	resp, err := d.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscovery))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		var st metav1.Status
		if json.Unmarshal(body, &st) == nil && st.Message != "" {
			return "", fmt.Errorf("GET %s: %s (%d)", p, st.Message, resp.StatusCode)
		}
		return "", fmt.Errorf("GET %s: %s", p, resp.Status)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return "", fmt.Errorf("GET %s: %w", p, err)
	}
	return resp.Header.Get("Content-Type"), nil
}

// ServerVersion returns the cluster's /version.
func (c *Client) ServerVersion(ctx context.Context) (*version.Info, error) {
	var v version.Info
	if _, err := c.disc.get(ctx, "/version", "application/json", &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// Aggregated discovery (apidiscovery.k8s.io/v2, GA since Kubernetes 1.30).
type groupDiscoveryList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Versions []struct {
			Version   string `json:"version"`
			Freshness string `json:"freshness"`
			Resources []struct {
				Resource     string `json:"resource"`
				Scope        string `json:"scope"`
				ResponseKind *struct {
					Kind string `json:"kind"`
				} `json:"responseKind"`
			} `json:"resources"`
		} `json:"versions"`
	} `json:"items"`
}

// ServerResources discovers every resource of every group version the
// cluster serves.
func (c *Client) ServerResources(ctx context.Context) (*APIResources, error) {
	out := &APIResources{Failed: map[string]string{}}
	for _, root := range []string{"/api", "/apis"} {
		var l groupDiscoveryList
		ct, err := c.disc.get(ctx, root, aggregatedAccept+",application/json", &l)
		if err != nil {
			return nil, err
		}
		if !isAggregated(ct) {
			if err := c.legacyResources(ctx, root, out); err != nil {
				return nil, err
			}
			continue
		}
		for _, g := range l.Items {
			for _, v := range g.Versions {
				gv := schema.GroupVersion{Group: g.Metadata.Name, Version: v.Version}
				if v.Freshness == "Stale" {
					out.Failed[gv.String()] = "discovery is stale (the API server can't reach the aggregated API)"
				}
				for _, r := range v.Resources {
					if r.ResponseKind == nil || r.ResponseKind.Kind == "" {
						continue
					}
					out.Resources = append(out.Resources, APIResource{GroupVersion: gv, Kind: r.ResponseKind.Kind, Resource: r.Resource, Namespaced: r.Scope == "Namespaced"})
				}
			}
		}
	}
	return out, nil
}

func isAggregated(contentType string) bool {
	_, params, err := mime.ParseMediaType(contentType)
	return err == nil && params["g"] == "apidiscovery.k8s.io" && params["as"] == "APIGroupDiscoveryList"
}

// legacyResources discovers one root the pre-aggregation way: the group
// list, then one request per group version.
func (c *Client) legacyResources(ctx context.Context, root string, out *APIResources) error {
	var gvs []string
	if root == "/api" {
		var v metav1.APIVersions
		if _, err := c.disc.get(ctx, root, "application/json", &v); err != nil {
			return err
		}
		gvs = v.Versions
	} else {
		var l metav1.APIGroupList
		if _, err := c.disc.get(ctx, root, "application/json", &l); err != nil {
			return err
		}
		for _, g := range l.Groups {
			for _, v := range g.Versions {
				gvs = append(gvs, v.GroupVersion)
			}
		}
	}
	type result struct {
		gv  string
		rs  []APIResource
		err error
	}
	res := make([]result, len(gvs))
	var wg sync.WaitGroup
	for i, s := range gvs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i].gv = s
			gv, err := schema.ParseGroupVersion(s)
			if err != nil {
				res[i].err = err
				return
			}
			var l metav1.APIResourceList
			if _, err := c.disc.get(ctx, root+"/"+s, "application/json", &l); err != nil {
				res[i].err = err
				return
			}
			for _, r := range l.APIResources {
				if strings.Contains(r.Name, "/") {
					continue
				}
				res[i].rs = append(res[i].rs, APIResource{GroupVersion: gv, Kind: r.Kind, Resource: r.Name, Namespaced: r.Namespaced})
			}
		}()
	}
	wg.Wait()
	for _, r := range res {
		if r.err != nil {
			out.Failed[r.gv] = r.err.Error()
			continue
		}
		out.Resources = append(out.Resources, r.rs...)
	}
	return ctx.Err()
}

// restMapper maps kinds to resources from discovery, refreshing on a miss.
type restMapper struct {
	mu    sync.Mutex // held across refreshes, so concurrent misses refresh in turn
	kinds map[schema.GroupVersionKind]APIResource
}

// NoKindMatchError reports a kind the cluster doesn't serve.
type NoKindMatchError struct {
	GroupVersionKind schema.GroupVersionKind
}

func (e *NoKindMatchError) Error() string {
	return fmt.Sprintf("no matches for kind %q in version %q", e.GroupVersionKind.Kind, e.GroupVersionKind.GroupVersion().String())
}

// ResetMapping forgets cached discovery, e.g. after CRDs were installed.
func (c *Client) ResetMapping() {
	c.mapper.mu.Lock()
	c.mapper.kinds = nil
	c.mapper.mu.Unlock()
}

// Mapping returns the resource of a kind. A miss refreshes discovery once,
// so kinds of CRDs installed earlier in the same run resolve.
func (c *Client) Mapping(ctx context.Context, apiVersion, kind string) (APIResource, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return APIResource{}, err
	}
	gvk := gv.WithKind(kind)
	m := &c.mapper
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.kinds[gvk]; ok {
		return r, nil
	}
	if err := c.refreshLocked(ctx); err != nil {
		return APIResource{}, err
	}
	if r, ok := m.kinds[gvk]; ok {
		return r, nil
	}
	return APIResource{}, &NoKindMatchError{GroupVersionKind: gvk}
}

func (c *Client) refreshLocked(ctx context.Context) error {
	rs, err := c.ServerResources(ctx)
	if err != nil {
		return fmt.Errorf("discovering API resources: %w", err)
	}
	c.setKindsLocked(rs)
	return nil
}

func (c *Client) setKindsLocked(rs *APIResources) {
	kinds := make(map[schema.GroupVersionKind]APIResource, len(rs.Resources))
	for _, r := range rs.Resources {
		if _, dup := kinds[r.GVK()]; !dup { // the first resource of a kind is its main one
			kinds[r.GVK()] = r
		}
	}
	c.mapper.kinds = kinds
}
