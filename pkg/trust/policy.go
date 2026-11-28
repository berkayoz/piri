// Package trust signs packages and verifies their signatures against a
// trust policy (docs/11 "Signing").
//
// Signatures use the cosign v3 format, so `cosign verify` accepts piri
// packages and piri accepts packages signed with `cosign sign`: an in-toto
// statement whose subject is the package's OCI manifest digest (predicate
// type https://sigstore.dev/cosign/sign/v1), signed as a DSSE envelope in a
// Sigstore bundle (v0.3), attached to the package through the OCI
// referrers API.
package trust

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	APIVersion = "piri.dev/v1alpha1"
	Kind       = "TrustPolicy"
)

// Policy is a parsed trust policy file.
//
//	apiVersion: piri.dev/v1alpha1
//	kind: TrustPolicy
//	rules:
//	  - match: oci://ghcr.io/acme/*
//	    keyless:
//	      issuer: https://token.actions.githubusercontent.com
//	      subject: https://github.com/acme/*/.github/workflows/release.yml@refs/tags/*
//	  - match: oci://ghcr.io/piri-pkgs/*
//	    key: ./keys/piri-pkgs.pub
//	  - match: "*"
//	    require: false
//
// The first rule whose match pattern matches the package's repository
// (oci://host/path, without tag or digest) applies. In patterns, issuers
// and subjects, "*" matches any run of characters, "/" included. A package
// that no rule matches may be unsigned.
type Policy struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	// TrustedRoot is a Sigstore trusted_root.json for keyless signatures
	// and transparency logs (private Sigstore deployments). Default: the
	// Sigstore public-good instance, through TUF.
	TrustedRoot string `yaml:"trustedRoot,omitempty"`
	Rules       []Rule `yaml:"rules"`

	// File is where the policy was read from ("" for none).
	File string `yaml:"-"`
}

// Rule is one trust policy rule.
type Rule struct {
	Match   string   `yaml:"match"`
	Keyless *Keyless `yaml:"keyless,omitempty"`
	// Key is a PEM public key file, relative to the policy file.
	Key string `yaml:"key,omitempty"`
	// TransparencyLog requires key signatures to have a verified
	// transparency log entry (keyless signatures always do).
	TransparencyLog bool `yaml:"transparencyLog,omitempty"`
	// Require: false allows unsigned packages. It's the only allowed value;
	// rules with keyless or key always require a signature.
	Require *bool `yaml:"require,omitempty"`

	match *regexp.Regexp
}

// Keyless identifies a keyless (Fulcio certificate) signer.
type Keyless struct {
	Issuer  string `yaml:"issuer"`
	Subject string `yaml:"subject"`
}

// RequiresSignature reports whether packages matching the rule must be signed.
func (r *Rule) RequiresSignature() bool { return r != nil && (r.Keyless != nil || r.Key != "") }

// Describe names the rule in messages.
func (r *Rule) Describe() string {
	switch {
	case r == nil:
		return "no trust policy rule"
	case r.Keyless != nil:
		return fmt.Sprintf("rule %q (keyless: issuer %s, subject %s)", r.Match, r.Keyless.Issuer, r.Keyless.Subject)
	case r.Key != "":
		return fmt.Sprintf("rule %q (key %s)", r.Match, r.Key)
	}
	return fmt.Sprintf("rule %q (require: false)", r.Match)
}

// DefaultFile is $XDG_CONFIG_HOME/piri/trust.yaml (or the OS user config
// directory).
func DefaultFile() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "piri", "trust.yaml")
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "piri", "trust.yaml")
}

// Load reads a trust policy. With file == "" it reads DefaultFile, and a
// missing default file is an empty policy (every package may be unsigned).
func Load(file string) (*Policy, error) {
	explicit := file != ""
	if !explicit {
		file = DefaultFile()
	}
	data, err := os.ReadFile(file)
	if err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return &Policy{APIVersion: APIVersion, Kind: Kind}, nil
		}
		return nil, fmt.Errorf("trust policy: %v", err)
	}
	p, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	p.File = file
	return p, nil
}

// Parse decodes and validates a trust policy. Unknown fields are errors.
func Parse(data []byte) (*Policy, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if p.APIVersion != APIVersion || p.Kind != Kind {
		return nil, fmt.Errorf("want apiVersion %s and kind %s, got %q and %q", APIVersion, Kind, p.APIVersion, p.Kind)
	}
	for i := range p.Rules {
		r := &p.Rules[i]
		at := fmt.Sprintf("rules[%d]", i)
		if r.Match == "" {
			return nil, fmt.Errorf("%s: match is required", at)
		}
		n := 0
		if r.Keyless != nil {
			n++
			if r.Keyless.Issuer == "" || r.Keyless.Subject == "" {
				return nil, fmt.Errorf("%s: keyless needs issuer and subject", at)
			}
		}
		if r.Key != "" {
			n++
		}
		if r.Require != nil {
			if *r.Require {
				return nil, fmt.Errorf("%s: require: true needs a signer; use keyless or key instead", at)
			}
			n++
		}
		if n != 1 {
			return nil, fmt.Errorf("%s: set exactly one of keyless, key, require: false", at)
		}
		if r.TransparencyLog && r.Key == "" {
			return nil, fmt.Errorf("%s: transparencyLog applies to key rules only (keyless signatures always have one)", at)
		}
		r.match = Glob(r.Match)
	}
	return &p, nil
}

// Glob compiles a pattern where "*" matches any run of characters.
func Glob(pattern string) *regexp.Regexp {
	parts := strings.Split(pattern, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("^" + strings.Join(parts, ".*") + "$")
}

// Match returns the rule for a package repository (oci://host/path), or
// nil if no rule matches.
func (p *Policy) Match(repo string) *Rule {
	for i := range p.Rules {
		if p.Rules[i].match.MatchString(repo) {
			return &p.Rules[i]
		}
	}
	return nil
}

// path resolves a file named in the policy relative to the policy file.
func (p *Policy) path(f string) string {
	if filepath.IsAbs(f) || p.File == "" {
		return f
	}
	return filepath.Join(filepath.Dir(p.File), f)
}
