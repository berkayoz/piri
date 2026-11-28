package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/retry"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/cache"
)

// Options configure a Client.
type Options struct {
	// ConfigFile is a Docker-style registry config with credentials
	// (--registry-config). Empty: the Docker config and its credential
	// helpers.
	ConfigFile string
	// PlainHTTP lists registries (host[:port]) to reach over plain HTTP,
	// or "*" for all. For local test registries only.
	PlainHTTP []string
	// HTTPClient overrides the transport (tests).
	HTTPClient *http.Client
}

// Client talks to OCI registries.
type Client struct {
	opts  Options
	auth  *auth.Client
	creds credentials.Store
}

// NewClient returns a client that reads credentials from the registry config.
func NewClient(opts Options) (*Client, error) {
	so := credentials.StoreOptions{AllowPlaintextPut: true, DetectDefaultNativeStore: true}
	var store credentials.Store
	var err error
	if opts.ConfigFile != "" {
		store, err = credentials.NewStore(opts.ConfigFile, so)
	} else {
		store, err = credentials.NewStoreFromDocker(so)
	}
	if err != nil {
		return nil, fmt.Errorf("registry credentials: %v", err)
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = retry.DefaultClient
	}
	ac := &auth.Client{
		Client:     hc,
		Cache:      auth.NewCache(),
		Credential: credentials.Credential(store),
		Header:     http.Header{"User-Agent": {"piri/" + version.Version}},
	}
	return &Client{opts: opts, auth: ac, creds: store}, nil
}

func (c *Client) plainHTTP(host string) bool {
	for _, h := range c.opts.PlainHTTP {
		if h == "*" || h == host {
			return true
		}
	}
	return false
}

func (c *Client) repo(r Ref) (*remote.Repository, error) {
	repo, err := remote.NewRepository(r.Registry + "/" + r.Repository)
	if err != nil {
		return nil, err
	}
	repo.Client = c.auth
	repo.PlainHTTP = c.plainHTTP(r.Registry)
	return repo, nil
}

// Login checks credentials against a registry and stores them.
func (c *Client) Login(ctx context.Context, host, user, password string) error {
	reg, err := remote.NewRegistry(host)
	if err != nil {
		return err
	}
	reg.Client = &auth.Client{Client: c.auth.Client, Cache: auth.NewCache(), Header: c.auth.Header}
	reg.PlainHTTP = c.plainHTTP(host)
	return credentials.Login(ctx, c.creds, reg, auth.Credential{Username: user, Password: password})
}

// Logout removes stored credentials for a registry.
func (c *Client) Logout(ctx context.Context, host string) error {
	return credentials.Logout(ctx, c.creds, host)
}

// wrap turns registry errors into messages that name the reference.
func wrap(r Ref, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errdef.ErrNotFound) {
		return fmt.Errorf("%s: %w", r, errdef.ErrNotFound)
	}
	return fmt.Errorf("%s: %w", r, err)
}

// Resolve returns the descriptor a tag or digest points to.
func (c *Client) Resolve(ctx context.Context, r Ref) (ocispec.Descriptor, error) {
	repo, err := c.repo(r)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	ref := r.Digest
	if ref == "" {
		ref = r.Tag
	}
	if ref == "" {
		return ocispec.Descriptor{}, fmt.Errorf("%s: a tag, a digest or --version is required", r)
	}
	d, err := repo.Resolve(ctx, ref)
	return d, wrap(r, err)
}

// FetchManifest fetches a manifest by digest and verifies it.
func (c *Client) FetchManifest(ctx context.Context, r Ref, d ocispec.Descriptor) ([]byte, error) {
	if d.Size > maxManifestSize {
		return nil, fmt.Errorf("%s: manifest is larger than %d MiB", r, maxManifestSize>>20)
	}
	repo, err := c.repo(r)
	if err != nil {
		return nil, err
	}
	rc, err := repo.Manifests().Fetch(ctx, d)
	if err != nil {
		return nil, wrap(r, err)
	}
	defer rc.Close()
	data, err := content.ReadAll(rc, d)
	return data, wrap(r, err)
}

// FetchBlob fetches a blob and verifies its size and digest.
func (c *Client) FetchBlob(ctx context.Context, r Ref, d ocispec.Descriptor) ([]byte, error) {
	repo, err := c.repo(r)
	if err != nil {
		return nil, err
	}
	rc, err := repo.Blobs().Fetch(ctx, d)
	if err != nil {
		return nil, wrap(r, err)
	}
	defer rc.Close()
	data, err := content.ReadAll(rc, d)
	return data, wrap(r, err)
}

// Tags lists a repository's tags.
func (c *Client) Tags(ctx context.Context, r Ref) ([]string, error) {
	repo, err := c.repo(r)
	if err != nil {
		return nil, err
	}
	var out []string
	err = repo.Tags(ctx, "", func(tags []string) error {
		out = append(out, tags...)
		return nil
	})
	return out, wrap(Ref{Registry: r.Registry, Repository: r.Repository}, err)
}

// Referrers lists manifests whose subject is the given manifest, filtered
// by artifact type (empty: all).
func (c *Client) Referrers(ctx context.Context, r Ref, subject ocispec.Descriptor, artifactType string) ([]ocispec.Descriptor, error) {
	repo, err := c.repo(r)
	if err != nil {
		return nil, err
	}
	var out []ocispec.Descriptor
	err = repo.Referrers(ctx, subject, artifactType, func(rs []ocispec.Descriptor) error {
		out = append(out, rs...)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Digest < out[j].Digest })
	return out, wrap(r, err)
}

// PushManifest uploads blobs that are missing, then the manifest, tagged
// if tag is not empty.
func (c *Client) PushManifest(ctx context.Context, r Ref, mediaType string, manifestData []byte, blobs map[digest.Digest][]byte, blobDescs []ocispec.Descriptor, tag string) (ocispec.Descriptor, error) {
	repo, err := c.repo(r)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	for _, d := range blobDescs {
		ok, err := repo.Blobs().Exists(ctx, d)
		if err != nil {
			return ocispec.Descriptor{}, wrap(r, err)
		}
		if ok {
			continue
		}
		if err := repo.Blobs().Push(ctx, d, bytes.NewReader(blobs[d.Digest])); err != nil {
			return ocispec.Descriptor{}, wrap(r, err)
		}
	}
	md := content.NewDescriptorFromBytes(mediaType, manifestData)
	var probe struct {
		ArtifactType string `json:"artifactType"`
	}
	_ = json.Unmarshal(manifestData, &probe)
	md.ArtifactType = probe.ArtifactType
	if tag != "" {
		err = repo.Manifests().PushReference(ctx, md, bytes.NewReader(manifestData), tag)
	} else {
		err = repo.Manifests().Push(ctx, md, bytes.NewReader(manifestData))
	}
	return md, wrap(r, err)
}

// ErrNotCached is wrapped by the errors of a Store without a client (an
// offline store) for blobs that aren't in its cache.
var ErrNotCached = errors.New("not in the package cache")

// Store fetches packages through the blob cache: a blob that's cached is
// never fetched again, and every blob is verified against its digest when
// it's read from the registry and from the cache. A Store with no Client
// reads only the cache.
type Store struct {
	Client *Client
	Cache  *cache.Cache
}

// NewStore returns a store with a client and a cache in cacheDir ("" for
// the default).
func NewStore(cacheDir string, opts Options) (*Store, error) {
	c, err := cache.New(cacheDir)
	if err != nil {
		return nil, err
	}
	cl, err := NewClient(opts)
	if err != nil {
		return nil, err
	}
	return &Store{Client: cl, Cache: c}, nil
}

// blob returns a blob from the cache, or fetches and caches it.
func (s *Store) blob(ctx context.Context, r Ref, d ocispec.Descriptor, isManifest bool) ([]byte, error) {
	data, err := s.Cache.Get(d.Digest.String())
	if err == nil {
		if d.Size > 0 && int64(len(data)) != d.Size {
			return nil, fmt.Errorf("%s: cached blob %s has size %d, want %d", r, d.Digest, len(data), d.Size)
		}
		return data, nil
	}
	if !errors.Is(err, cache.ErrNotFound) {
		return nil, err
	}
	if s.Client == nil {
		return nil, fmt.Errorf("%s: blob %s is %w, and no registry is configured", r, d.Digest, ErrNotCached)
	}
	if isManifest {
		data, err = s.Client.FetchManifest(ctx, r, d)
	} else {
		data, err = s.Client.FetchBlob(ctx, r, d)
	}
	if err != nil {
		return nil, err
	}
	if _, err := s.Cache.Put(data, d.Digest.String()); err != nil {
		return nil, err
	}
	return data, nil
}

// Pin resolves a reference to its manifest digest. References that already
// carry a digest don't contact the registry.
func (s *Store) Pin(ctx context.Context, r Ref) (Ref, error) {
	if r.Digest != "" {
		return r, nil
	}
	if s.Client == nil {
		return Ref{}, fmt.Errorf("%s: can't resolve a tag without a registry", r)
	}
	d, err := s.Client.Resolve(ctx, r)
	if err != nil {
		return Ref{}, err
	}
	return r.WithDigest(d.Digest.String()), nil
}

// ResolveVersion picks the highest tag that satisfies a constraint
// (docs/03 "Version constraints": pre-releases match only constraints that
// name one) and pins it.
func (s *Store) ResolveVersion(ctx context.Context, r Ref, constraint string) (Ref, string, error) {
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return Ref{}, "", fmt.Errorf("version %q: %v", constraint, err)
	}
	if s.Client == nil {
		return Ref{}, "", fmt.Errorf("%s: can't resolve a version without a registry", r)
	}
	tags, err := s.Client.Tags(ctx, r)
	if err != nil {
		return Ref{}, "", err
	}
	pre := strings.Contains(constraint, "-")
	var best *semver.Version
	var bestTag string
	for _, t := range tags {
		v := VersionForTag(t)
		if v == nil || (v.Prerelease() != "" && !pre) || !c.Check(v) {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best, bestTag = v, t
		}
	}
	if best == nil {
		return Ref{}, "", fmt.Errorf("%s: no version matches %q (%d tags)", r.Repo(), constraint, len(tags))
	}
	pinned, err := s.Pin(ctx, r.WithTag(bestTag))
	if err != nil {
		return Ref{}, "", err
	}
	return pinned, best.Original(), nil
}

// Package fetches a pinned package's manifest and config (no code).
func (s *Store) Package(ctx context.Context, r Ref) (*Package, error) {
	if r.Digest == "" {
		return nil, fmt.Errorf("%s: internal error: reference is not pinned", r)
	}
	md := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.Digest(r.Digest), Size: -1}
	raw, err := s.blobManifest(ctx, r, md)
	if err != nil {
		return nil, err
	}
	var om ocispec.Manifest
	if err := json.Unmarshal(raw, &om); err != nil {
		return nil, fmt.Errorf("%s: bad OCI manifest: %v", r, err)
	}
	if err := checkPackageManifest(r, &om); err != nil {
		return nil, err
	}
	cfg, err := s.blob(ctx, r, om.Config, false)
	if err != nil {
		return nil, err
	}
	return parsePackage(r, raw, cfg)
}

// blobManifest fetches a manifest whose size isn't known yet: from the
// cache, or by resolving the digest first.
func (s *Store) blobManifest(ctx context.Context, r Ref, d ocispec.Descriptor) ([]byte, error) {
	if data, err := s.Cache.Get(d.Digest.String()); err == nil {
		return data, nil
	} else if !errors.Is(err, cache.ErrNotFound) {
		return nil, err
	}
	if s.Client == nil {
		return nil, fmt.Errorf("%s is %w, and no registry is configured", r, ErrNotCached)
	}
	rd, err := s.Client.Resolve(ctx, Ref{Registry: r.Registry, Repository: r.Repository, Digest: r.Digest})
	if err != nil {
		return nil, err
	}
	// The content is verified against rd.Digest, so it must be the digest
	// asked for, whatever the registry answers.
	if rd.Digest != d.Digest {
		return nil, fmt.Errorf("%s: registry resolved digest %s to %s", r, d.Digest, rd.Digest)
	}
	return s.blob(ctx, r, rd, true)
}

// Layer fetches a layer of a package (through the cache), with a size
// limit; it returns nil, nil if the package has no layer of that type.
func (s *Store) Layer(ctx context.Context, p *Package, mediaType string) ([]byte, error) {
	l := p.Layer(mediaType)
	if l == nil {
		return nil, nil
	}
	limit := int64(maxSchemaSize)
	switch mediaType {
	case ReadmeMediaType:
		limit = maxReadmeSize
	case ContentMediaType:
		limit = 1 << 62 // checked in checkPackageManifest
	}
	if l.Size > limit {
		return nil, fmt.Errorf("%s: %s layer is larger than %d MiB", p.Ref, mediaType, limit>>20)
	}
	return s.blob(ctx, p.Ref, *l, false)
}

// Push uploads a built artifact under a tag. If the tag exists and points
// to a package with the same content, nothing is pushed and existed is
// true. If it points to different content, Push fails unless force is set:
// registries can't enforce immutability, so the client does (docs/03
// "Publishing").
func (s *Store) Push(ctx context.Context, r Ref, a *Artifact, force bool) (pinned Ref, existed bool, err error) {
	if r.Tag == "" || r.Digest != "" {
		return Ref{}, false, fmt.Errorf("%s: internal error: push needs a tag", r)
	}
	d, err := s.Client.Resolve(ctx, r)
	switch {
	case err == nil:
		prev, perr := s.Package(ctx, r.WithDigest(d.Digest.String()))
		if perr == nil && prev.Layer(ContentMediaType).Digest == a.Content.Digest {
			return r.WithDigest(d.Digest.String()), true, nil
		}
		if !force {
			what := "different content"
			if perr != nil {
				what = "something that is not this package (" + perr.Error() + ")"
			}
			return Ref{}, false, fmt.Errorf("%s already exists and points to %s (%s); versions are immutable, so bump metadata.version, or pass --force to overwrite", r, what, d.Digest)
		}
	case errors.Is(err, errdef.ErrNotFound):
	default:
		return Ref{}, false, err
	}
	md, err := s.Client.PushManifest(ctx, r, ocispec.MediaTypeImageManifest, a.Manifest, a.Blobs, a.Layers, r.Tag)
	if err != nil {
		return Ref{}, false, err
	}
	for _, l := range a.Layers {
		if _, err := s.Cache.Put(a.Blobs[l.Digest], l.Digest.String()); err != nil {
			return Ref{}, false, err
		}
	}
	if _, err := s.Cache.Put(a.Manifest, md.Digest.String()); err != nil {
		return Ref{}, false, err
	}
	return r.WithDigest(md.Digest.String()), false, nil
}

// Manifest fetches a pinned OCI image manifest (through the cache)
// without checking what kind of artifact it describes.
func (s *Store) Manifest(ctx context.Context, r Ref) (*ocispec.Manifest, []byte, error) {
	if r.Digest == "" {
		return nil, nil, fmt.Errorf("%s: internal error: reference is not pinned", r)
	}
	md := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.Digest(r.Digest), Size: -1}
	raw, err := s.blobManifest(ctx, r, md)
	if err != nil {
		return nil, nil, err
	}
	var om ocispec.Manifest
	if err := json.Unmarshal(raw, &om); err != nil {
		return nil, nil, fmt.Errorf("%s: bad OCI manifest: %v", r, err)
	}
	if om.MediaType != "" && om.MediaType != ocispec.MediaTypeImageManifest {
		return nil, nil, fmt.Errorf("%s: unsupported manifest media type %s", r, om.MediaType)
	}
	return &om, raw, nil
}

// Blob fetches a blob of a repository through the cache, verified against
// its digest.
func (s *Store) Blob(ctx context.Context, r Ref, d ocispec.Descriptor) ([]byte, error) {
	return s.blob(ctx, r, d, false)
}

// IsHelmChart reports whether a manifest describes a Helm chart.
func IsHelmChart(om *ocispec.Manifest) bool { return om.Config.MediaType == HelmConfigMediaType }
