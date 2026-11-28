package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"k8s.io/client-go/discovery"

	"piri.dev/piri/pkg/k8s/profile"
)

// Discovered is a kube profile discovered from a cluster.
type Discovered struct {
	File    *profile.File
	Profile *profile.Profile
	// APIResourcesDigest is sha256 over the sorted API resource list, as
	// recorded in release revisions (docs/07 "Release storage").
	APIResourcesDigest string
	// Warnings are API groups whose discovery failed (an aggregated API
	// that is down, for example); their kinds are missing from the profile.
	Warnings []string
}

// DiscoverProfile builds the kube profile of the cluster: its version and
// every API resource it serves, with scopes. Rendering with it is the same
// as rendering with the file `piri kube-profile dump` writes.
func (c *Client) DiscoverProfile(ctx context.Context) (*Discovered, error) {
	c.Discovery.Invalidate()
	sv, err := c.Discovery.ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("discovering the server version: %w", err)
	}
	_, lists, err := c.Discovery.ServerGroupsAndResources()
	d := &Discovered{}
	if err != nil {
		var gd *discovery.ErrGroupDiscoveryFailed
		if !asGroupDiscovery(err, &gd) {
			return nil, fmt.Errorf("discovering API resources: %w", err)
		}
		for gv, e := range gd.Groups {
			d.Warnings = append(d.Warnings, fmt.Sprintf("API %s: discovery failed: %v", gv, e))
		}
		sort.Strings(d.Warnings)
	}
	f := &profile.File{APIVersion: "piri.dev/v1alpha1", Kind: "KubeProfile", KubeVersion: strings.TrimPrefix(sv.GitVersion, "v")}
	seen := map[string]bool{}
	for _, l := range lists {
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") { // subresources
				continue
			}
			key := l.GroupVersion + "/" + r.Kind
			if seen[key] {
				continue
			}
			seen[key] = true
			ns := r.Namespaced
			f.APIResources = append(f.APIResources, profile.FileResource{APIVersion: l.GroupVersion, Kind: r.Kind, Namespaced: &ns})
		}
	}
	sort.Slice(f.APIResources, func(i, j int) bool {
		a, b := f.APIResources[i], f.APIResources[j]
		if a.APIVersion != b.APIVersion {
			return a.APIVersion < b.APIVersion
		}
		return a.Kind < b.Kind
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := profile.FromFile(f, nil)
	if err != nil {
		return nil, fmt.Errorf("cluster version %s: %w", f.KubeVersion, err)
	}
	d.File, d.Profile = f, p
	sum, _ := json.Marshal(f.APIResources)
	h := sha256.Sum256(sum)
	d.APIResourcesDigest = "sha256:" + hex.EncodeToString(h[:])
	return d, nil
}

func asGroupDiscovery(err error, out **discovery.ErrGroupDiscoveryFailed) bool {
	if e, ok := err.(*discovery.ErrGroupDiscoveryFailed); ok {
		*out = e
		return true
	}
	return false
}
