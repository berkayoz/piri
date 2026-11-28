package policy

import (
	"bytes"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// File is a shared policy file, read with --policy (docs/06
// "Configuration and custom rules"):
//
//	apiVersion: piri.dev/v1alpha1
//	kind: Policy
//	rules:
//	  PIRI001: error
//	  PIRI004: off
//
// It holds what the policy section of a Release file (M3) holds.
type File struct {
	APIVersion string           `yaml:"apiVersion"`
	Kind       string           `yaml:"kind"`
	Rules      map[string]Level `yaml:"rules,omitempty"`
	// Starlark lists custom policy files; they are planned for M3.
	Starlark []map[string]any `yaml:"starlark,omitempty"`
}

// Load reads and validates a policy file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return cfg, nil
}

// Parse decodes a policy file. Unknown fields are errors.
func Parse(data []byte) (*Config, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if f.APIVersion != "piri.dev/v1alpha1" || f.Kind != "Policy" {
		return nil, fmt.Errorf("want apiVersion piri.dev/v1alpha1, kind Policy; got %q %q", f.APIVersion, f.Kind)
	}
	if len(f.Starlark) > 0 {
		return nil, fmt.Errorf("starlark: custom Starlark policy functions are not supported yet (planned for M3)")
	}
	cfg := &Config{Rules: f.Rules}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}
