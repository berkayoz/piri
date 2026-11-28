package release

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/values"
)

// File is a Release file (docs/07 "Release file"): a client-side document
// that declares a release, checked into Git.
//
//	apiVersion: piri.dev/v1alpha1
//	kind: Release
//	metadata: {name: myapp, namespace: web}
//	spec:
//	  package: oci://ghcr.io/acme/myapp:1.4.0
//	  valuesFiles: [values/prod.yaml]
//	  values: {replicas: 3}
//	  transforms: []
//	  policy: {}
//	  apply: {timeout: 10m, atomic: false, forceConflicts: false, prune: true}
//	  history: {max: 10}
type File struct {
	APIVersion string   `yaml:"apiVersion"`
	Kind       string   `yaml:"kind"`
	Metadata   FileMeta `yaml:"metadata"`
	Spec       FileSpec `yaml:"spec"`

	// Dir is the directory of the file; relative paths resolve against it.
	Dir string `yaml:"-"`
	// Path is the file the release was read from.
	Path string `yaml:"-"`
}

// FileMeta names the release.
type FileMeta struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace,omitempty"`
}

// FileSpec is the release's desired state.
type FileSpec struct {
	Package string `yaml:"package"`
	// Version is a constraint for an oci:// package without a tag (the
	// --version flag).
	Version     string         `yaml:"version,omitempty"`
	ValuesFiles []string       `yaml:"valuesFiles,omitempty"`
	Values      yaml.Node      `yaml:"values,omitempty"`
	Transforms  []any          `yaml:"transforms,omitempty"`
	Policy      map[string]any `yaml:"policy,omitempty"`
	Apply       ApplySpec      `yaml:"apply,omitempty"`
	History     HistorySpec    `yaml:"history,omitempty"`
}

// ApplySpec holds the apply options of a Release file.
type ApplySpec struct {
	Timeout        Duration `yaml:"timeout,omitempty"`
	Atomic         *bool    `yaml:"atomic,omitempty"`
	ForceConflicts *bool    `yaml:"forceConflicts,omitempty"`
	Prune          *bool    `yaml:"prune,omitempty"`
}

// HistorySpec bounds stored revisions.
type HistorySpec struct {
	Max int `yaml:"max,omitempty"`
}

// Duration is a time.Duration written as "10m".
type Duration struct{ time.Duration }

// UnmarshalYAML parses a Go duration string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q", n.Line, s)
	}
	if v <= 0 {
		return fmt.Errorf("line %d: duration must be positive", n.Line)
	}
	d.Duration = v
	return nil
}

// LoadFile reads and validates a Release file.
func LoadFile(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := ParseFile(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f.Path, f.Dir = path, filepath.Dir(abs)
	return f, nil
}

// ParseFile decodes a Release file. Unknown fields are errors.
func ParseFile(data []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if f.APIVersion != "piri.dev/v1alpha1" || f.Kind != "Release" {
		return nil, fmt.Errorf("want apiVersion piri.dev/v1alpha1, kind Release; got %q %q", f.APIVersion, f.Kind)
	}
	if f.Metadata.Name == "" {
		return nil, fmt.Errorf("metadata.name is required")
	}
	if err := ValidateName(f.Metadata.Name); err != nil {
		return nil, fmt.Errorf("metadata.name: %w", err)
	}
	if strings.TrimSpace(f.Spec.Package) == "" {
		return nil, fmt.Errorf("spec.package is required")
	}
	if f.Spec.History.Max < 0 {
		return nil, fmt.Errorf("spec.history.max must not be negative")
	}
	return &f, nil
}

// ValuesLayer returns spec.values as a values layer (nil if unset). Key
// order and line numbers are kept.
func (f *File) ValuesLayer() (*values.Values, error) {
	n := f.Spec.Values
	if n.Kind == 0 || (n.Kind == yaml.ScalarNode && n.Tag == "!!null") {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("spec.values must be a mapping")
	}
	b, err := yaml.Marshal(&n)
	if err != nil {
		return nil, err
	}
	name := f.Path
	if name == "" {
		name = "release file"
	}
	return values.Parse(name+" (spec.values)", b)
}

// Resolve returns p relative to the file's directory (unchanged if
// absolute or an oci:// reference).
func (f *File) Resolve(p string) string {
	if p == "" || p == "-" || strings.HasPrefix(p, "oci://") || filepath.IsAbs(p) || f.Dir == "" {
		return p
	}
	return filepath.Join(f.Dir, p)
}
