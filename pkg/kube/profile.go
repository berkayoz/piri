package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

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
	sv, err := c.ServerVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering the server version: %w", err)
	}
	rs, err := c.ServerResources(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering API resources: %w", err)
	}
	c.mapper.mu.Lock()
	c.setKindsLocked(rs) // the apply that follows maps kinds with it
	c.mapper.mu.Unlock()
	d := &Discovered{}
	for gv, e := range rs.Failed {
		d.Warnings = append(d.Warnings, fmt.Sprintf("API %s: discovery failed: %v", gv, e))
	}
	sort.Strings(d.Warnings)
	f := &profile.File{APIVersion: "piri.dev/v1alpha1", Kind: "KubeProfile", KubeVersion: strings.TrimPrefix(sv.GitVersion, "v")}
	seen := map[string]bool{}
	for _, r := range rs.Resources {
		key := r.GroupVersion.String() + "/" + r.Kind
		if seen[key] {
			continue
		}
		seen[key] = true
		ns := r.Namespaced
		f.APIResources = append(f.APIResources, profile.FileResource{APIVersion: r.GroupVersion.String(), Kind: r.Kind, Namespaced: &ns})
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
