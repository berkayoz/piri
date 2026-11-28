package registry

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
	"oras.land/oras-go/v2/registry"
)

// Scheme prefixes OCI package references.
const Scheme = "oci://"

// Ref is an OCI package reference: oci://registry/repository[:tag][@digest].
type Ref struct {
	Registry   string
	Repository string
	Tag        string
	Digest     string
}

// IsRef reports whether s is an OCI reference (starts with oci://).
func IsRef(s string) bool { return strings.HasPrefix(s, Scheme) }

// ParseRef parses "oci://host/repo", "oci://host/repo:tag",
// "oci://host/repo@sha256:..." or "oci://host/repo:tag@sha256:...".
func ParseRef(s string) (Ref, error) {
	rest, ok := strings.CutPrefix(s, Scheme)
	if !ok {
		return Ref{}, fmt.Errorf("%q is not an OCI reference (want oci://registry/repository[:tag])", s)
	}
	var r Ref
	if i := strings.Index(rest, "@"); i >= 0 {
		rest, r.Digest = rest[:i], rest[i+1:]
	}
	// A tag follows the last ":" after the last "/" (a ":" before it is a port).
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		rest, r.Tag = rest[:i], rest[i+1:]
	}
	p, err := registry.ParseReference(rest)
	if err != nil {
		return Ref{}, fmt.Errorf("%s: %v", s, err)
	}
	r.Registry, r.Repository = p.Registry, p.Repository
	if r.Tag != "" {
		if err := (registry.Reference{Registry: r.Registry, Repository: r.Repository, Reference: r.Tag}).ValidateReferenceAsTag(); err != nil {
			return Ref{}, fmt.Errorf("%s: invalid tag %q", s, r.Tag)
		}
	}
	if r.Digest != "" {
		if err := (registry.Reference{Registry: r.Registry, Repository: r.Repository, Reference: r.Digest}).ValidateReferenceAsDigest(); err != nil {
			return Ref{}, fmt.Errorf("%s: invalid digest %q", s, r.Digest)
		}
	}
	return r, nil
}

// String is the full reference with scheme.
func (r Ref) String() string {
	s := r.Repo()
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Repo is the repository without tag or digest ("oci://host/repo").
func (r Ref) Repo() string { return Scheme + r.Registry + "/" + r.Repository }

// WithDigest returns the reference pinned to a digest (the tag is kept for
// display).
func (r Ref) WithDigest(d string) Ref { r.Digest = d; return r }

// WithTag returns the reference with a tag and no digest.
func (r Ref) WithTag(t string) Ref { r.Tag, r.Digest = t, ""; return r }

// Child appends a path to the repository: oci://ghcr.io/acme + "myapp".
func (r Ref) Child(name string) Ref {
	return Ref{Registry: r.Registry, Repository: r.Repository + "/" + name}
}

func (r Ref) oras() string {
	s := r.Registry + "/" + r.Repository
	if r.Digest != "" {
		return s + "@" + r.Digest
	}
	if r.Tag != "" {
		return s + ":" + r.Tag
	}
	return s
}

// TagForVersion turns a SemVer version into an OCI tag. Tags can't
// contain "+", so build metadata uses "_" (as Helm does).
func TagForVersion(v string) string { return strings.ReplaceAll(v, "+", "_") }

// VersionForTag is the inverse of TagForVersion; it returns nil for tags
// that aren't strict SemVer versions.
func VersionForTag(tag string) *semver.Version {
	v, err := semver.StrictNewVersion(strings.ReplaceAll(tag, "_", "+"))
	if err != nil {
		return nil
	}
	return v
}
