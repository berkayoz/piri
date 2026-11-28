// Package profile describes the target cluster a package is rendered for: its
// Kubernetes version and the API resources it serves.
package profile

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/types"
)

// Profile is the static description of a target cluster.
type Profile struct {
	Version *semver.Version
	Bundle  *types.Bundle
	// apis holds "group/version" and "group/version/Kind" entries.
	apis map[string]bool
	// namespaced maps "apiVersion/Kind" to scope for known resources.
	namespaced map[string]bool
}

// New builds a profile for a Kubernetes version (e.g. "1.34" or "1.34.4").
// The default API set is every GA resource in the bundle; extraAPIs adds
// entries such as "monitoring.coreos.com/v1/ServiceMonitor" or "batch/v1beta1".
func New(version string, extraAPIs []string) (*Profile, error) {
	v, err := semver.NewVersion(strings.TrimPrefix(version, "v"))
	if err != nil {
		return nil, fmt.Errorf("invalid Kubernetes version %q: %w", version, err)
	}
	minor := fmt.Sprintf("%d.%d", v.Major(), v.Minor())
	b, err := kubedata.Load(minor)
	if err != nil {
		return nil, err
	}
	if strings.Count(strings.TrimPrefix(version, "v"), ".") < 2 {
		// "1.34" means the bundle's patch release.
		if bv, err := semver.NewVersion(b.KubeVersion); err == nil {
			v = bv
		}
	}
	p := &Profile{Version: v, Bundle: b, apis: map[string]bool{}, namespaced: map[string]bool{}}
	for _, r := range b.Resources {
		p.namespaced[r.APIVersion()+"/"+r.Kind] = r.Namespaced
		if isPrerelease(r.Version) {
			continue
		}
		p.apis[r.APIVersion()] = true
		p.apis[r.APIVersion()+"/"+r.Kind] = true
	}
	for _, a := range extraAPIs {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		p.apis[a] = true
		if i := strings.LastIndex(a, "/"); i > 0 && strings.Contains(a[:i], "/") {
			p.apis[a[:i]] = true // "g/v/Kind" implies "g/v"
		}
	}
	return p, nil
}

func isPrerelease(version string) bool {
	return strings.Contains(version, "alpha") || strings.Contains(version, "beta")
}

// Has reports whether the cluster serves an API. The argument is either an
// apiVersion ("apps/v1") or an apiVersion plus kind ("apps/v1/Deployment").
func (p *Profile) Has(api string) bool { return p.apis[api] }

// APIs returns the sorted API list.
func (p *Profile) APIs() []string {
	out := make([]string, 0, len(p.apis))
	for a := range p.apis {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// Scope reports whether a kind is namespaced; known is false for kinds the
// profile has no information about (e.g. CRDs before M1).
func (p *Profile) Scope(apiVersion, kind string) (namespaced, known bool) {
	ns, ok := p.namespaced[apiVersion+"/"+kind]
	return ns, ok
}

// AddScope records the scope of a custom kind, e.g. from a CRD the package
// ships, so its objects get namespace defaulting like built-in kinds.
func (p *Profile) AddScope(apiVersion, kind string, namespaced bool) {
	p.namespaced[apiVersion+"/"+kind] = namespaced
}

// Clone returns a copy that can be extended (AddScope) independently.
func (p *Profile) Clone() *Profile {
	c := &Profile{Version: p.Version, Bundle: p.Bundle, apis: make(map[string]bool, len(p.apis)), namespaced: make(map[string]bool, len(p.namespaced))}
	for k, v := range p.apis {
		c.apis[k] = v
	}
	for k, v := range p.namespaced {
		c.namespaced[k] = v
	}
	return c
}

// Minor returns "major.minor".
func (p *Profile) Minor() string { return fmt.Sprintf("%d.%d", p.Version.Major(), p.Version.Minor()) }

// File is the on-disk kube profile format, as `piri kube-profile dump`
// (M3) will write it and `piri render --profile` reads it:
//
//	apiVersion: piri.dev/v1alpha1
//	kind: KubeProfile
//	kubeVersion: 1.34.4
//	apiResources:
//	  - {apiVersion: apps/v1, kind: Deployment, namespaced: true}
//	  - {apiVersion: monitoring.coreos.com/v1, kind: ServiceMonitor, namespaced: true}
//
// When apiResources is present it replaces the default API set (GA kinds of
// the bundled minor) with exactly the listed resources.
type File struct {
	APIVersion   string         `yaml:"apiVersion" json:"apiVersion"`
	Kind         string         `yaml:"kind" json:"kind"`
	KubeVersion  string         `yaml:"kubeVersion" json:"kubeVersion"`
	APIResources []FileResource `yaml:"apiResources,omitempty" json:"apiResources,omitempty"`
}

// FileResource is one served API resource in a profile file.
type FileResource struct {
	APIVersion string `yaml:"apiVersion" json:"apiVersion"`
	Kind       string `yaml:"kind" json:"kind"`
	Namespaced *bool  `yaml:"namespaced,omitempty" json:"namespaced,omitempty"`
}

// FromFile builds a profile from a parsed profile file plus extra APIs.
func FromFile(f *File, extraAPIs []string) (*Profile, error) {
	if f.APIVersion != "piri.dev/v1alpha1" || f.Kind != "KubeProfile" {
		return nil, fmt.Errorf("want apiVersion piri.dev/v1alpha1, kind KubeProfile; got %s %s", f.APIVersion, f.Kind)
	}
	if f.KubeVersion == "" {
		return nil, fmt.Errorf("kubeVersion is required")
	}
	p, err := New(f.KubeVersion, extraAPIs)
	if err != nil {
		return nil, err
	}
	if f.APIResources == nil {
		return p, nil
	}
	p.apis = map[string]bool{}
	for i, r := range f.APIResources {
		if r.APIVersion == "" || r.Kind == "" {
			return nil, fmt.Errorf("apiResources[%d]: apiVersion and kind are required", i)
		}
		p.apis[r.APIVersion] = true
		p.apis[r.APIVersion+"/"+r.Kind] = true
		if r.Namespaced != nil {
			p.namespaced[r.APIVersion+"/"+r.Kind] = *r.Namespaced
		} else if _, known := p.namespaced[r.APIVersion+"/"+r.Kind]; !known {
			return nil, fmt.Errorf("apiResources[%d]: %s/%s is not a built-in kind; set namespaced", i, r.APIVersion, r.Kind)
		}
	}
	for _, a := range extraAPIs {
		if a = strings.TrimSpace(a); a != "" {
			p.apis[a] = true
		}
	}
	return p, nil
}

// BundledIn returns the bundled minors (oldest first) whose default
// profile version satisfies a spec.kube.versions constraint. An empty
// constraint matches every bundled minor.
func BundledIn(constraint string) ([]string, error) {
	avail := kubedata.Available()
	if constraint == "" {
		return avail, nil
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, minor := range avail {
		p, err := New(minor, nil)
		if err != nil {
			return nil, err
		}
		if c.Check(p.Version) {
			out = append(out, minor)
		}
	}
	return out, nil
}
