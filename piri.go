// Package piri is the embeddable API for the pure half of the piri pipeline
// (docs/02-architecture.md#embedding-as-a-library): GitOps tools and
// controllers can render packages without shelling out to the CLI.
//
//	r := piri.NewRenderer(piri.WithKubeVersion("1.34"))
//	res, err := r.Render(ctx, piri.RenderRequest{
//	    Package: "./myapp",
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
	"strings"

	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/policy"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/values"
)

// Result is a render result: phases of normalized objects, notes and
// warnings. Use its YAML, JSON and Inventory methods to serialize it.
type Result = render.Result

// OutputOptions controls serialization of a Result.
type OutputOptions = render.OutputOptions

// Renderer renders packages. It is safe for concurrent use; each Render
// call evaluates in its own sandbox.
type Renderer struct{ opts options }

type options struct {
	profile     *profile.Profile
	kubeVersion string
	maxSteps    uint64
	strictKinds bool
	policy      *policy.Config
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

// NewRenderer returns a Renderer.
func NewRenderer(opts ...Option) *Renderer {
	r := &Renderer{}
	for _, o := range opts {
		o(&r.opts)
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
	// Package is a local package directory; its path: dependencies are
	// resolved relative to it. OCI references (oci://...) are planned for M2.
	Package string
	Values  []ValuesSource
	Release ReleaseInfo
}

// Render renders a package. Cancelling ctx stops the evaluation.
func (r *Renderer) Render(ctx context.Context, req RenderRequest) (*Result, error) {
	if strings.Contains(req.Package, "://") {
		return nil, fmt.Errorf("%s: only local package directories are supported yet (OCI is planned for M2)", req.Package)
	}
	rr := render.Request{
		Context:     ctx,
		PackageDir:  req.Package,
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
