package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/eval"
)

// File is a shared policy file, read with --policy (docs/06
// "Configuration and custom rules"):
//
//	apiVersion: piri.dev/v1alpha1
//	kind: Policy
//	rules:
//	  PIRI001: error
//	  PIRI004: off
//	  ORG001: warn
//	starlark:
//	  - file: policy/org.star
//
// It holds what the policy section of a Release file holds (FromSpec).
// Starlark files are relative to the policy file.
type File struct {
	APIVersion string           `yaml:"apiVersion"`
	Kind       string           `yaml:"kind"`
	Rules      map[string]Level `yaml:"rules,omitempty"`
	Starlark   []Starlark       `yaml:"starlark,omitempty"`
}

// Load reads and validates a policy file, embedding its Starlark files.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := ParseIn(data, filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return cfg, nil
}

// Parse decodes a policy file. Starlark files are read relative to the
// current directory. Unknown fields are errors.
func Parse(data []byte) (*Config, error) { return ParseIn(data, "") }

// ParseIn decodes a policy file whose Starlark files are relative to baseDir.
func ParseIn(data []byte, baseDir string) (*Config, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if f.APIVersion != "piri.dev/v1alpha1" || f.Kind != "Policy" {
		return nil, fmt.Errorf("want apiVersion piri.dev/v1alpha1, kind Policy; got %q %q", f.APIVersion, f.Kind)
	}
	return finish(&Config{Rules: f.Rules, Starlark: f.Starlark}, baseDir)
}

// FromSpec decodes a Release file's spec.policy ({rules, starlark}; docs/06,
// docs/07) whose Starlark files are relative to baseDir. raw is YAML or
// JSON bytes or a decoded value. Starlark files that already carry their
// sources (a stored revision) aren't read again.
func FromSpec(raw any, baseDir string) (*Config, error) {
	var data []byte
	switch x := raw.(type) {
	case nil:
		return &Config{}, nil
	case *Config:
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		data = b
	case []byte:
		var v any
		if err := yaml.Unmarshal(x, &v); err != nil {
			return nil, fmt.Errorf("policy: %v", err)
		}
		return FromSpec(v, baseDir)
	default:
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("policy: %v", err)
		}
		data = b
	}
	var cfg Config
	if !bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("policy: %v", err)
		}
	}
	return finish(&cfg, baseDir)
}

func finish(cfg *Config, baseDir string) (*Config, error) {
	for i := range cfg.Starlark {
		s := &cfg.Starlark[i]
		if s.File == "" || len(s.Sources) > 0 {
			continue
		}
		src, err := eval.ReadSources(baseDir, s.File)
		if err != nil {
			return nil, fmt.Errorf("starlark[%d]: %v", i, err)
		}
		s.Sources = src
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}
