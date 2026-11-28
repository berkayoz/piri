package helmcompat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"sigs.k8s.io/yaml"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/cache"
	"piri.dev/piri/pkg/registry"
)

// Source names a chart: a repository and a chart name in it. Repo is an
// oci:// registry path (oci://registry-1.docker.io/bitnamicharts) or the
// URL of a classic chart repository (https://charts.jetstack.io).
type Source struct {
	Repo  string
	Chart string
}

// IsOCI reports whether the repository is an OCI registry.
func (s Source) IsOCI() bool { return registry.IsRef(s.Repo) }

// Ref is the OCI reference of the chart (oci://host/path/chart), for OCI
// sources.
func (s Source) Ref() string { return strings.TrimSuffix(s.Repo, "/") + "/" + s.Chart }

func (s Source) String() string {
	if s.IsOCI() {
		return s.Ref()
	}
	return s.Chart + " from " + s.Repo
}

// Validate checks the repository URL and chart name.
func (s Source) Validate() error {
	if s.Chart == "" || strings.ContainsAny(s.Chart, "/:@ ") {
		return fmt.Errorf("chart %q must be a chart name", s.Chart)
	}
	if s.IsOCI() {
		r, err := registry.ParseRef(s.Ref())
		if err != nil {
			return err
		}
		if r.Tag != "" || r.Digest != "" {
			return fmt.Errorf("repo %s must not have a tag or digest", s.Repo)
		}
		return nil
	}
	u, err := url.Parse(s.Repo)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("repo %q must be an oci:// reference or an http(s):// chart repository URL", s.Repo)
	}
	return nil
}

// Pin is a resolved chart version.
type Pin struct {
	Version string
	// Digest is the OCI manifest digest for OCI charts, else the sha256 of
	// the chart archive.
	Digest string
	// Ref is the pinned OCI reference (oci://host/repo:tag@sha256:...),
	// or "<repo URL>/<chart>:<version>" for chart repositories.
	Ref string
}

// Fetcher fetches charts through piri's content-addressed cache.
type Fetcher struct {
	Store *registry.Store
	// HTTP is the client for chart repositories (nil: a default client).
	HTTP *http.Client
}

// MaxIndexSize bounds a chart repository's index.yaml.
const MaxIndexSize = 128 << 20

// Resolve picks the highest chart version matching constraint (an exact
// version is a constraint too), fetches it into the cache and returns it
// with its pin (docs/03 "piri deps update").
func (f *Fetcher) Resolve(ctx context.Context, src Source, constraint string) (*Chart, Pin, error) {
	if err := src.Validate(); err != nil {
		return nil, Pin{}, err
	}
	if constraint == "" {
		return nil, Pin{}, fmt.Errorf("%s: a version constraint is required (version: 1.2.x)", src)
	}
	if src.IsOCI() {
		r, err := registry.ParseRef(src.Ref())
		if err != nil {
			return nil, Pin{}, err
		}
		var pinned registry.Ref
		var v string
		if exact, err := semver.StrictNewVersion(constraint); err == nil {
			pinned, err = f.Store.Pin(ctx, r.WithTag(registry.TagForVersion(exact.Original())))
			if err != nil {
				return nil, Pin{}, err
			}
			v = exact.Original()
		} else if pinned, v, err = f.Store.ResolveVersion(ctx, r, constraint); err != nil {
			return nil, Pin{}, err
		}
		ch, err := f.ociChart(ctx, pinned)
		if err != nil {
			return nil, Pin{}, err
		}
		if err := checkChartVersion(ch, src, v); err != nil {
			return nil, Pin{}, err
		}
		return ch, Pin{Version: v, Digest: pinned.Digest, Ref: pinned.String()}, nil
	}
	idx, err := f.index(ctx, src)
	if err != nil {
		return nil, Pin{}, err
	}
	e, err := idx.pick(src, constraint)
	if err != nil {
		return nil, Pin{}, err
	}
	ch, err := f.download(ctx, src, e, e.Digest)
	if err != nil {
		return nil, Pin{}, err
	}
	if err := checkChartVersion(ch, src, e.Version); err != nil {
		return nil, Pin{}, err
	}
	return ch, Pin{Version: e.Version, Digest: ch.Digest, Ref: strings.TrimSuffix(src.Repo, "/") + "/" + src.Chart + ":" + e.Version}, nil
}

// Fetch loads a pinned chart, from the cache when it's there (docs/03:
// commands other than deps update use only the lockfile).
func (f *Fetcher) Fetch(ctx context.Context, src Source, version, digest string) (*Chart, error) {
	if err := src.Validate(); err != nil {
		return nil, err
	}
	var ch *Chart
	if src.IsOCI() {
		r, err := registry.ParseRef(src.Ref())
		if err != nil {
			return nil, err
		}
		if ch, err = f.ociChart(ctx, r.WithTag(registry.TagForVersion(version)).WithDigest(digest)); err != nil {
			return nil, err
		}
	} else {
		if data, err := f.Store.Cache.Get(digest); err == nil {
			if ch, err = Load(data); err != nil {
				return nil, fmt.Errorf("%s %s: %w", src, version, err)
			}
		} else if !errors.Is(err, cache.ErrNotFound) {
			return nil, err
		} else {
			idx, err := f.index(ctx, src)
			if err != nil {
				return nil, err
			}
			e, err := idx.pick(src, version)
			if err != nil {
				return nil, err
			}
			if e.Version != version {
				return nil, fmt.Errorf("%s: version %s is no longer in the repository", src, version)
			}
			if ch, err = f.download(ctx, src, e, digest); err != nil {
				return nil, err
			}
		}
		if ch.Digest != digest {
			return nil, fmt.Errorf("%s %s: archive digest %s doesn't match the pinned %s", src, version, ch.Digest, digest)
		}
	}
	if err := checkChartVersion(ch, src, version); err != nil {
		return nil, err
	}
	return ch, nil
}

func checkChartVersion(ch *Chart, src Source, v string) error {
	if ch.Name != src.Chart {
		return fmt.Errorf("%s: the archive contains chart %q", src, ch.Name)
	}
	if ch.Version != v && strings.TrimPrefix(ch.Version, "v") != strings.TrimPrefix(v, "v") {
		return fmt.Errorf("%s: version %s contains chart version %s", src, v, ch.Version)
	}
	return nil
}

// OCIChart fetches a pinned OCI reference that may be a Helm chart. It
// returns nil, nil if the artifact isn't a chart.
func (f *Fetcher) OCIChart(ctx context.Context, r registry.Ref) (*Chart, error) {
	om, _, err := f.Store.Manifest(ctx, r)
	if err != nil {
		return nil, err
	}
	if !registry.IsHelmChart(om) {
		return nil, nil
	}
	return f.chartLayer(ctx, r, om)
}

func (f *Fetcher) ociChart(ctx context.Context, r registry.Ref) (*Chart, error) {
	om, _, err := f.Store.Manifest(ctx, r)
	if err != nil {
		return nil, err
	}
	if !registry.IsHelmChart(om) {
		return nil, fmt.Errorf("%s is not a Helm chart (config media type %s)", r, om.Config.MediaType)
	}
	return f.chartLayer(ctx, r, om)
}

func (f *Fetcher) chartLayer(ctx context.Context, r registry.Ref, om *ocispec.Manifest) (*Chart, error) {
	var layer *ocispec.Descriptor
	for i, l := range om.Layers {
		if l.MediaType == ChartLayerMediaType || l.MediaType == LegacyChartLayerMediaType {
			if layer != nil {
				return nil, fmt.Errorf("%s: more than one chart layer", r)
			}
			layer = &om.Layers[i]
		}
	}
	if layer == nil {
		return nil, fmt.Errorf("%s: Helm chart has no %s layer", r, ChartLayerMediaType)
	}
	if layer.Size > MaxArchiveSize {
		return nil, fmt.Errorf("%s: chart archive is larger than %d MiB", r, MaxArchiveSize>>20)
	}
	data, err := f.Store.Blob(ctx, r, *layer)
	if err != nil {
		return nil, err
	}
	ch, err := Load(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r, err)
	}
	return ch, nil
}

// indexFile is a chart repository's index.yaml.
type indexFile struct {
	Entries map[string][]indexEntry `json:"entries"`
}

type indexEntry struct {
	Version string   `json:"version"`
	URLs    []string `json:"urls"`
	Digest  string   `json:"digest"`
}

func (f *Fetcher) client() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (f *Fetcher) get(ctx context.Context, u string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "piri/"+version.Version)
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %v", u, err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("GET %s: larger than %d MiB", u, max>>20)
	}
	return data, nil
}

func (f *Fetcher) index(ctx context.Context, src Source) (*indexFile, error) {
	base, err := url.Parse(strings.TrimSuffix(src.Repo, "/") + "/")
	if err != nil {
		return nil, err
	}
	u := base.ResolveReference(&url.URL{Path: "index.yaml"})
	data, err := f.get(ctx, u.String(), MaxIndexSize)
	if err != nil {
		return nil, fmt.Errorf("chart repository %s: %w", src.Repo, err)
	}
	var idx indexFile
	if err := yaml.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("chart repository %s: index.yaml: %v", src.Repo, err)
	}
	return &idx, nil
}

// pick returns the highest version matching constraint. Pre-releases only
// match constraints that name one (docs/03 "Version constraints").
func (idx *indexFile) pick(src Source, constraint string) (*indexEntry, error) {
	entries, ok := idx.Entries[src.Chart]
	if !ok {
		return nil, fmt.Errorf("chart repository %s has no chart %q", src.Repo, src.Chart)
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return nil, fmt.Errorf("version %q: %v", constraint, err)
	}
	pre := strings.Contains(constraint, "-")
	var best *indexEntry
	var bestV *semver.Version
	for i := range entries {
		e := &entries[i]
		v, err := semver.NewVersion(e.Version)
		if err != nil || (v.Prerelease() != "" && !pre) || !c.Check(v) {
			continue
		}
		if bestV == nil || v.GreaterThan(bestV) {
			best, bestV = e, v
		}
	}
	if best == nil {
		return nil, fmt.Errorf("%s: no version matches %q (%d versions)", src, constraint, len(entries))
	}
	return best, nil
}

// download fetches a chart archive from a repository, checks it against
// want (the index's digest, or the pinned one) and caches it.
func (f *Fetcher) download(ctx context.Context, src Source, e *indexEntry, want string) (*Chart, error) {
	if len(e.URLs) == 0 {
		return nil, fmt.Errorf("%s %s: the index lists no URL", src, e.Version)
	}
	ref, err := url.Parse(e.URLs[0])
	if err != nil {
		return nil, fmt.Errorf("%s %s: bad URL %q", src, e.Version, e.URLs[0])
	}
	// Relative URLs are relative to the repository (cilium's index).
	base, err := url.Parse(strings.TrimSuffix(src.Repo, "/") + "/")
	if err != nil {
		return nil, err
	}
	data, err := f.get(ctx, base.ResolveReference(ref).String(), MaxArchiveSize)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", src, e.Version, err)
	}
	got := cache.Digest(data)
	if want != "" {
		if !strings.HasPrefix(want, "sha256:") {
			want = "sha256:" + want
		}
		if got != want {
			return nil, fmt.Errorf("%s %s: downloaded archive has digest %s, want %s", src, e.Version, got, want)
		}
	}
	if _, err := f.Store.Cache.Put(data, got); err != nil {
		return nil, err
	}
	ch, err := Load(data)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", src, e.Version, err)
	}
	return ch, nil
}

// ParseRepoRef parses a chart in a chart repository given as a package
// reference: "https://charts.example.com/path/<chart>[:<version>]", the
// repository URL followed by the chart name (docs/09 "--helm-repo ...
// --chart name" is the same thing as two flags).
func ParseRepoRef(s string) (src Source, version string, ok bool) {
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return Source{}, "", false
	}
	i := strings.LastIndex(s, "/")
	if i < len("https://") {
		return Source{}, "", false
	}
	repo, name := s[:i], s[i+1:]
	if n, v, found := strings.Cut(name, ":"); found {
		name, version = n, v
	}
	if name == "" || strings.Count(repo, "/") < 2 {
		return Source{}, "", false
	}
	return Source{Repo: repo, Chart: name}, version, true
}

// RepoRef is the inverse of ParseRepoRef.
func RepoRef(src Source, version string) string {
	s := strings.TrimSuffix(src.Repo, "/") + "/" + src.Chart
	if version != "" {
		s += ":" + version
	}
	return s
}
