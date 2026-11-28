// Package piri is the embeddable API for the pure half of the piri pipeline
// (docs/02-architecture.md#embedding-as-a-library): GitOps tools and
// controllers can render packages without shelling out to the CLI.
//
//	r := piri.NewRenderer(piri.WithCache(dir), piri.WithKubeVersion("1.34"))
//	res, err := r.Render(ctx, piri.RenderRequest{
//	    Package: "oci://ghcr.io/acme/myapp:1.4.0",
//	    Values:  []piri.ValuesSource{piri.File("prod.yaml")},
//	    Release: piri.ReleaseInfo{Name: "myapp", Namespace: "web"},
//	})
//
// Render is pure: the same request against the same package gives
// byte-identical output, and res.InputDigest identifies the inputs.
package piri

import (
	"context"
	"encoding/json"
	"fmt"

	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/policy"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/values"
)

// Result is a render result: phases of normalized objects, notes and
// warnings. Use its YAML, JSON and Inventory methods to serialize it.
type Result = render.Result

// OutputOptions controls serialization of a Result.
type OutputOptions = render.OutputOptions

// Renderer renders packages. It is safe for concurrent use; each Render
// call evaluates in its own sandbox. Packages and dependencies fetched
// from registries share one content-addressed cache.
type Renderer struct {
	opts options
	res  *resolve.Resolver
}

type options struct {
	profile        *profile.Profile
	kubeVersion    string
	maxSteps       uint64
	strictKinds    bool
	policy         *policy.Config
	cacheDir       string
	registryConfig string
	plainHTTP      []string
	verify         VerifyFunc
}

// Option configures a Renderer.
type Option func(*options)

// WithProfile renders against a kube profile (see profile.New and
// profile.FromFile). It overrides WithKubeVersion.
func WithProfile(p *profile.Profile) Option { return func(o *options) { o.profile = p } }

// WithKubeVersion renders against a bundled Kubernetes minor's default profile.
func WithKubeVersion(v string) Option { return func(o *options) { o.kubeVersion = v } }

// WithMaxSteps sets the Starlark execution step budget.
func WithMaxSteps(n uint64) Option { return func(o *options) { o.maxSteps = n } }

// WithStrictKinds fails renders that contain kinds unknown to the profile.
func WithStrictKinds() Option { return func(o *options) { o.strictKinds = true } }

// WithPolicy sets the levels of policy rules (PIRI001...). Renders fail
// on error-level violations; the default levels are in policy.Rules.
func WithPolicy(c *policy.Config) Option { return func(o *options) { o.policy = c } }

// WithCache sets the package cache directory (default
// $XDG_CACHE_HOME/piri). Blobs are verified against their digest on read.
func WithCache(dir string) Option { return func(o *options) { o.cacheDir = dir } }

// WithRegistryConfig reads registry credentials from a Docker-style config
// file instead of the Docker config and its credential helpers.
func WithRegistryConfig(file string) Option { return func(o *options) { o.registryConfig = file } }

// WithPlainHTTP reaches these registries (host[:port]) over plain HTTP.
// For local test registries only.
func WithPlainHTTP(hosts ...string) Option {
	return func(o *options) { o.plainHTTP = append(o.plainHTTP, hosts...) }
}

// VerifyFunc checks a package fetched from a registry. ref is its pinned
// reference without the oci:// scheme (ghcr.io/acme/myapp@sha256:...), the
// form cosign and sigstore-go take.
type VerifyFunc func(ctx context.Context, ref string) error

// WithVerifier calls v for every package fetched from a registry (the root
// and each locked dependency) before its code runs; a non-nil error fails
// the render. piri doesn't verify signatures itself: use it to plug in
// cosign, sigstore-go or notation. A signature on a published root covers
// its embedded piri.lock, which pins every dependency by digest.
func WithVerifier(v VerifyFunc) Option { return func(o *options) { o.verify = v } }

// NewRenderer returns a Renderer.
func NewRenderer(opts ...Option) *Renderer {
	r := &Renderer{}
	for _, o := range opts {
		o(&r.opts)
	}
	r.res = &resolve.Resolver{
		CacheDir: r.opts.cacheDir,
		Registry: registry.Options{ConfigFile: r.opts.registryConfig, PlainHTTP: r.opts.plainHTTP},
	}
	if v := r.opts.verify; v != nil {
		r.res.Verify = func(ctx context.Context, _ *resolve.Node, pkg *registry.Package) error {
			ref := pkg.Ref // pinned
			if err := v(ctx, ref.Registry+"/"+ref.Repository+"@"+ref.Digest); err != nil {
				return fmt.Errorf("%s: verification failed: %w", ref, err)
			}
			return nil
		}
	}
	return r
}

// ReleaseInfo names the release a package is rendered for.
type ReleaseInfo struct {
	Name      string // default: the package name
	Namespace string // default: "default"
}

// ValuesSource is one values layer. Layers apply in order, later ones win.
type ValuesSource struct {
	file string
	set  *render.SetArg
	data map[string]any
}

// File is a YAML or JSON values file.
func File(path string) ValuesSource { return ValuesSource{file: path} }

// Set is a --set style assignment ("a.b=1,c=x"), with type inference.
func Set(expr string) ValuesSource {
	return ValuesSource{set: &render.SetArg{Kind: values.SetInfer, Arg: expr}}
}

// SetString is a --set-string style assignment.
func SetString(expr string) ValuesSource {
	return ValuesSource{set: &render.SetArg{Kind: values.SetString, Arg: expr}}
}

// SetJSON is a --set-json style assignment ("a={...}").
func SetJSON(expr string) ValuesSource {
	return ValuesSource{set: &render.SetArg{Kind: values.SetJSON, Arg: expr}}
}

// Values is an in-memory values tree (as decoded from YAML or JSON).
// Map keys iterate in sorted order, since Go maps have none.
func Values(v map[string]any) ValuesSource { return ValuesSource{data: v} }

// RenderRequest describes one render.
type RenderRequest struct {
	// Package is a package directory (its path: dependencies resolve
	// relative to it), a .piri.tgz archive, or an OCI reference:
	// oci://host/repo:tag, oci://host/repo@sha256:..., or oci://host/repo
	// with Version.
	Package string
	// Version is a version constraint for an OCI reference without a tag
	// ("^1.4"); the highest matching tag is used.
	Version string
	Values  []ValuesSource
	Release ReleaseInfo
}

// Render renders a package. Cancelling ctx stops the evaluation.
func (r *Renderer) Render(ctx context.Context, req RenderRequest) (*Result, error) {
	if req.Version != "" && !registry.IsRef(req.Package) {
		return nil, fmt.Errorf("%s: Version applies to oci:// references only", req.Package)
	}
	res := r.res
	if req.Version != "" {
		// The resolver is shared; give this request its own constraint.
		res = &resolve.Resolver{CacheDir: r.res.CacheDir, Registry: r.res.Registry, Store: mustStore(r.res), Version: req.Version, Verify: r.res.Verify}
	}
	rr := render.Request{
		Resolver:    res,
		Context:     ctx,
		Package:     req.Package,
		ReleaseName: req.Release.Name,
		Namespace:   req.Release.Namespace,
		Profile:     r.opts.profile,
		KubeVersion: r.opts.kubeVersion,
		MaxSteps:    r.opts.maxSteps,
		StrictKinds: r.opts.strictKinds,
		Policy:      r.opts.policy,
	}
	if rr.Profile != nil {
		rr.KubeVersion = ""
	}
	// Request applies files, then layers, then sets; keep the caller's
	// order by turning everything after the first non-file into layers.
	for _, v := range req.Values {
		switch {
		case v.file != "" && len(rr.Layers) == 0:
			rr.ValuesFiles = append(rr.ValuesFiles, v.file)
		case v.file != "":
			l, err := values.LoadFile(v.file)
			if err != nil {
				return nil, err
			}
			rr.Layers = append(rr.Layers, l)
		case v.set != nil:
			l, err := values.ParseSet(v.set.Kind, v.set.Arg)
			if err != nil {
				return nil, err
			}
			rr.Layers = append(rr.Layers, l)
		default:
			l := values.New()
			if v.data != nil {
				// Round-trip through JSON to normalize Go number types.
				b, err := json.Marshal(v.data)
				if err != nil {
					return nil, fmt.Errorf("values: %w", err)
				}
				d, err := values.FromJSON(b)
				if err != nil {
					return nil, fmt.Errorf("values: %w", err)
				}
				l.Data = d.(map[string]any)
			}
			rr.Layers = append(rr.Layers, l)
		}
	}
	return render.Render(rr)
}

// mustStore returns the shared resolver's store (nil if it can't be
// created; the resolve then reports the error).
func mustStore(r *resolve.Resolver) *registry.Store {
	s, _ := r.RegistryStore()
	return s
}
