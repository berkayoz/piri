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
	APIVersion string   `yaml:"apiVersion"`
	Kind       string   `yaml:"kind"`
	Metadata   Metadata `yaml:"metadata"`
	Spec       Spec     `yaml:"spec"`
}

type Metadata struct {
	Name        string       `yaml:"name"`
	Version     string       `yaml:"version"`
	Description string       `yaml:"description,omitempty"`
	Home        string       `yaml:"home,omitempty"`
	Sources     []string     `yaml:"sources,omitempty"`
	License     string       `yaml:"license,omitempty"`
	Maintainers []Maintainer `yaml:"maintainers,omitempty"`
	Keywords    []string     `yaml:"keywords,omitempty"`
	Icon        string       `yaml:"icon,omitempty"`
}

type Maintainer struct {
	Name  string `yaml:"name"`
	Email string `yaml:"email,omitempty"`
	URL   string `yaml:"url,omitempty"`
}

type Spec struct {
	Type           string       `yaml:"type"`
	AppVersion     string       `yaml:"appVersion,omitempty"`
	Entrypoint     string       `yaml:"entrypoint,omitempty"`
	PiriVersion    string       `yaml:"piriVersion,omitempty"`
	MultiNamespace bool         `yaml:"multiNamespace,omitempty"`
	Kube           Kube         `yaml:"kube,omitempty"`
	Values         Values       `yaml:"values,omitempty"`
	CRDs           CRDs         `yaml:"crds,omitempty"`
	Dependencies   []Dependency `yaml:"dependencies,omitempty"`
}

type Kube struct {
	Versions       string `yaml:"versions,omitempty"`
	DefaultProfile string `yaml:"defaultProfile,omitempty"`
}

type Values struct {
	Schema string `yaml:"schema,omitempty"`
}

type CRDs struct {
	Install   []string `yaml:"install,omitempty"`
	TypesOnly []string `yaml:"typesOnly,omitempty"`
}

type Dependency struct {
	Name    string   `yaml:"name"`
	Ref     string   `yaml:"ref,omitempty"`
	Version string   `yaml:"version,omitempty"`
	Path    string   `yaml:"path,omitempty"`
	Helm    *HelmDep `yaml:"helm,omitempty"`
}

type HelmDep struct {
	Repo  string `yaml:"repo"`
	Chart string `yaml:"chart"`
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
