// Package manifest parses and validates piri.yaml.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	"gopkg.in/yaml.v3"
)

const (
	APIVersion = "piri.dev/v1alpha1"
	Kind       = "Package"
	FileName   = "piri.yaml"

	TypeApplication = "application"
	TypeLibrary     = "library"
)

// Manifest is the parsed piri.yaml.
type Manifest struct {
	APIVersion string   `yaml:"apiVersion" json:"apiVersion"`
	Kind       string   `yaml:"kind" json:"kind"`
	Metadata   Metadata `yaml:"metadata" json:"metadata"`
	Spec       Spec     `yaml:"spec" json:"spec"`
}

type Metadata struct {
	Name        string       `yaml:"name" json:"name"`
	Version     string       `yaml:"version" json:"version"`
	Description string       `yaml:"description,omitempty" json:"description,omitempty"`
	Home        string       `yaml:"home,omitempty" json:"home,omitempty"`
	Sources     []string     `yaml:"sources,omitempty" json:"sources,omitempty"`
	License     string       `yaml:"license,omitempty" json:"license,omitempty"`
	Maintainers []Maintainer `yaml:"maintainers,omitempty" json:"maintainers,omitempty"`
	Keywords    []string     `yaml:"keywords,omitempty" json:"keywords,omitempty"`
	Icon        string       `yaml:"icon,omitempty" json:"icon,omitempty"`
}

type Maintainer struct {
	Name  string `yaml:"name" json:"name"`
	Email string `yaml:"email,omitempty" json:"email,omitempty"`
	URL   string `yaml:"url,omitempty" json:"url,omitempty"`
}

type Spec struct {
	Type           string       `yaml:"type" json:"type"`
	AppVersion     string       `yaml:"appVersion,omitempty" json:"appVersion,omitempty"`
	Entrypoint     string       `yaml:"entrypoint,omitempty" json:"entrypoint,omitempty"`
	PiriVersion    string       `yaml:"piriVersion,omitempty" json:"piriVersion,omitempty"`
	MultiNamespace bool         `yaml:"multiNamespace,omitempty" json:"multiNamespace,omitempty"`
	Kube           Kube         `yaml:"kube,omitempty" json:"kube,omitzero"`
	Values         Values       `yaml:"values,omitempty" json:"values,omitzero"`
	CRDs           CRDs         `yaml:"crds,omitempty" json:"crds,omitzero"`
	Dependencies   []Dependency `yaml:"dependencies,omitempty" json:"dependencies,omitempty"`
}

type Kube struct {
	Versions       string `yaml:"versions,omitempty" json:"versions,omitempty"`
	DefaultProfile string `yaml:"defaultProfile,omitempty" json:"defaultProfile,omitempty"`
}

type Values struct {
	Schema string `yaml:"schema,omitempty" json:"schema,omitempty"`
}

type CRDs struct {
	Install   []string `yaml:"install,omitempty" json:"install,omitempty"`
	TypesOnly []string `yaml:"typesOnly,omitempty" json:"typesOnly,omitempty"`
}

type Dependency struct {
	Name    string   `yaml:"name" json:"name"`
	Ref     string   `yaml:"ref,omitempty" json:"ref,omitempty"`
	Version string   `yaml:"version,omitempty" json:"version,omitempty"`
	Path    string   `yaml:"path,omitempty" json:"path,omitempty"`
	Helm    *HelmDep `yaml:"helm,omitempty" json:"helm,omitempty"`
}

// HelmDep is a Helm chart dependency (docs/08).
type HelmDep struct {
	Repo  string `yaml:"repo" json:"repo"`
	Chart string `yaml:"chart" json:"chart"`
	// AllowNondeterministic keeps the first render of values that change
	// between renders outside Secret data, with a warning, instead of
	// failing (docs/08 "Non-deterministic charts").
	AllowNondeterministic bool `yaml:"allowNondeterministic,omitempty" json:"allowNondeterministic,omitempty"`
}

var (
	nameRe  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

var reservedAliases = map[string]bool{"k8s": true, "crd": true, "std": true, "self": true, "piri": true}

// Parse decodes and validates a manifest. Unknown fields are errors.
func Parse(data []byte) (*Manifest, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	m.applyDefaults()
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *Manifest) applyDefaults() {
	if m.Spec.Type == "" {
		m.Spec.Type = TypeApplication
	}
	if m.Spec.Type == TypeApplication {
		if m.Spec.Entrypoint == "" {
			m.Spec.Entrypoint = "main.star"
		}
	}
}

// Validate checks the manifest rules from docs/03-packages.md.
func (m *Manifest) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if m.APIVersion != APIVersion {
		add("apiVersion must be %q, got %q", APIVersion, m.APIVersion)
	}
	if m.Kind != Kind {
		add("kind must be %q, got %q", Kind, m.Kind)
	}
	if !nameRe.MatchString(m.Metadata.Name) || len(m.Metadata.Name) > 53 {
		add("metadata.name %q must be a DNS-1123 label of at most 53 characters", m.Metadata.Name)
	}
	if _, err := semver.StrictNewVersion(m.Metadata.Version); err != nil {
		add("metadata.version %q is not a valid SemVer version", m.Metadata.Version)
	}
	switch m.Spec.Type {
	case TypeApplication:
	case TypeLibrary:
		if m.Spec.Entrypoint != "" {
			add("spec.entrypoint is not allowed for library packages")
		}
		if m.Spec.Values.Schema != "" {
			add("spec.values is not allowed for library packages")
		}
		if len(m.Spec.CRDs.Install) > 0 {
			add("spec.crds.install is not allowed for library packages")
		}
	default:
		add("spec.type must be %q or %q, got %q", TypeApplication, TypeLibrary, m.Spec.Type)
	}
	if m.Spec.PiriVersion != "" {
		if _, err := semver.NewConstraint(m.Spec.PiriVersion); err != nil {
			add("spec.piriVersion: %v", err)
		}
	}
	if m.Spec.Kube.Versions != "" {
		if _, err := semver.NewConstraint(m.Spec.Kube.Versions); err != nil {
			add("spec.kube.versions: %v", err)
		}
	}
	if s := m.Spec.Values.Schema; s != "" && s != "schema.star" && s != "values.schema.json" &&
		!strings.HasSuffix(s, ".star") && !strings.HasSuffix(s, ".json") {
		add("spec.values.schema must be a .star or .json file, got %q", s)
	}
	seen := map[string]bool{}
	for i, d := range m.Spec.Dependencies {
		p := fmt.Sprintf("spec.dependencies[%d]", i)
		if !identRe.MatchString(d.Name) || reservedAliases[d.Name] {
			add("%s.name %q must be a Starlark identifier and not one of k8s, crd, std, self, piri", p, d.Name)
		}
		if seen[d.Name] {
			add("%s.name %q is duplicated", p, d.Name)
		}
		seen[d.Name] = true
		sources := 0
		for _, set := range []bool{d.Ref != "", d.Path != "", d.Helm != nil} {
			if set {
				sources++
			}
		}
		if sources != 1 {
			add("%s must set exactly one of ref, path, helm", p)
		}
		if h := d.Helm; h != nil {
			if h.Repo == "" || h.Chart == "" {
				add("%s.helm needs repo and chart", p)
			} else if !strings.HasPrefix(h.Repo, "oci://") && !strings.HasPrefix(h.Repo, "https://") && !strings.HasPrefix(h.Repo, "http://") {
				add("%s.helm.repo %q must be an oci:// reference or an http(s):// chart repository URL", p, h.Repo)
			}
			if d.Version == "" {
				add("%s: Helm chart dependencies need a version constraint (version: 15.x)", p)
			}
		}
	}
	return errors.Join(errs...)
}

// CheckPiriVersion reports whether the running piri satisfies spec.piriVersion.
func (m *Manifest) CheckPiriVersion(running string) error {
	if m.Spec.PiriVersion == "" {
		return nil
	}
	c, err := semver.NewConstraint(m.Spec.PiriVersion)
	if err != nil {
		return err
	}
	v, err := semver.NewVersion(running)
	if err != nil {
		return err
	}
	// Development builds (pre-releases) are compared by their release version.
	rel, _ := v.SetPrerelease("")
	if !c.Check(&rel) {
		return fmt.Errorf("package %s requires piri %s, this is piri %s", m.Metadata.Name, m.Spec.PiriVersion, running)
	}
	return nil
}

// CheckKubeVersion reports whether a Kubernetes version is in spec.kube.versions.
func (m *Manifest) CheckKubeVersion(v *semver.Version) error {
	if m.Spec.Kube.Versions == "" {
		return nil
	}
	c, err := semver.NewConstraint(m.Spec.Kube.Versions)
	if err != nil {
		return err
	}
	// Vendor builds such as 1.31.2-gke.100 or 1.30.4+k3s1 are SemVer
	// pre-releases, which ranges like ">=1.29.0" reject. Kubernetes uses
	// the suffix for distribution builds, not pre-releases, so compare the
	// release version only.
	if v.Prerelease() != "" || v.Metadata() != "" {
		v = semver.New(v.Major(), v.Minor(), v.Patch(), "", "")
	}
	if !c.Check(v) {
		return fmt.Errorf("package %s supports Kubernetes %s, target is %s (use --skip-kube-version-check to override)",
			m.Metadata.Name, m.Spec.Kube.Versions, v)
	}
	return nil
}
