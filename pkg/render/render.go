// Package render runs the pure half of the piri pipeline:
// package + values + kube profile -> normalized, ordered objects.
package render

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/policy"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/transform"
	"piri.dev/piri/pkg/values"
)

// SetArg is one --set style flag.
type SetArg struct {
	Kind values.SetKind
	Arg  string
}

// Request describes one render.
type Request struct {
	// Context cancels the evaluation when done (optional).
	Context context.Context
	// Profile overrides ProfileFile and KubeVersion (library use).
	Profile *profile.Profile

	// Package is a package directory, a .piri.tgz archive or an oci://
	// reference.
	Package string
	// Resolver resolves Package and its OCI dependencies (nil: the default
	// cache and registry credentials).
	Resolver    *resolve.Resolver
	ValuesFiles []string
	Sets        []SetArg
	// Layers are extra values layers applied after files and before Sets.
	Layers []*values.Values

	ReleaseName string // default: package name
	Namespace   string // default: "default"

	// ProfileFile is a kube profile file (see profile.File). It can't be
	// combined with KubeVersion.
	ProfileFile          string
	KubeVersion          string   // default: package defaultProfile, else newest bundled
	APIVersions          []string // added to the profile's API list
	SkipKubeVersionCheck bool
	StrictKinds          bool

	// ReverseMapOrder makes every ctx.values map iterate in reverse source
	// order. piri lint uses it to find output that depends on map order.
	ReverseMapOrder bool

	// Transforms are the release transforms (docs/06), applied after the
	// result is assembled and before Normalize. Starlark transforms must
	// carry their sources (transform.Load embeds them).
	Transforms []transform.Transform

	// Policy sets policy rule levels and Starlark policies (nil: the
	// defaults).
	Policy *policy.Config
	// SkipPolicy leaves out the Policy stage (Result.Policy runs it later).
	SkipPolicy bool

	MaxSteps uint64 // default eval.DefaultMaxSteps, at most eval.MaxStepsCap
	// MaxObjects bounds the number of rendered objects (default DefaultMaxObjects).
	MaxObjects int
	// MaxOutput bounds the serialized output in bytes (default DefaultMaxOutput).
	MaxOutput int
	Debug     io.Writer
}

// Object is one rendered object.
type Object struct {
	Data  map[string]any
	Phase string
	// Package is the name@version of the dependency whose code built the
	// object; empty for the package being rendered.
	Package string
	Source  string          // "main.star:12:20", or "" if unknown
	Pos     syntax.Position // where the object was built, if known
	// Fields maps data paths of the object's parts ("spec.template.spec.
	// containers[0]") to where they were built, for the parts built
	// separately: typed sub-objects and dict literals with a "name" key.
	// Policy findings about a part point there. Shared between clones.
	Fields map[string]syntax.Position
	Typed  bool // validated against a known schema
	// AliasPath is the path of dependency aliases from the root package
	// to the dependency that rendered the object ("redis/common"); empty
	// for the root package's own objects. Transform targets select on it
	// (source).
	AliasPath string
	// Weight orders the objects of a phase in sequential waves before kind
	// waves (Helm hook weights, docs/08); 0 for everything else.
	Weight int
	// Generated holds the values of Secret keys a Helm chart generated
	// (docs/08 "Non-deterministic charts"). They aren't in Data or in any
	// output; the applier creates missing keys from them.
	Generated map[string][]byte
}

// Origin is Package and Source combined ("redis@1.0.0 main.star:3:9").
func (o *Object) Origin() string { return strings.TrimSpace(o.Package + " " + o.Source) }

// fieldPos returns where the part at a data path was built: the
// innermost recorded part that contains it.
func (o *Object) fieldPos(path string) (syntax.Position, bool) {
	for path != "" {
		if p, ok := o.Fields[path]; ok {
			return p, true
		}
		i := strings.LastIndexAny(path, ".[")
		if i < 0 {
			break
		}
		path = path[:i]
	}
	return syntax.Position{}, false
}

func (o *Object) clone() *Object {
	c := *o
	c.Data = values.DeepCopy(o.Data).(map[string]any)
	if o.Generated != nil {
		c.Generated = make(map[string][]byte, len(o.Generated))
		for k, v := range o.Generated {
			c.Generated[k] = append([]byte(nil), v...)
		}
	}
	return &c
}

// Ref returns "group/Kind namespace/name".
func (o *Object) Ref() string {
	ns := o.Namespace()
	if ns != "" {
		ns += "/"
	}
	return fmt.Sprintf("%s %s%s", o.GroupKind(), ns, o.Name())
}

func (o *Object) APIVersion() string { s, _ := o.Data["apiVersion"].(string); return s }
func (o *Object) Kind() string       { s, _ := o.Data["kind"].(string); return s }
func (o *Object) meta() map[string]any {
	m, _ := o.Data["metadata"].(map[string]any)
	return m
}
func (o *Object) Name() string      { s, _ := o.meta()["name"].(string); return s }
func (o *Object) Namespace() string { s, _ := o.meta()["namespace"].(string); return s }

// Group returns the API group ("" for core).
func (o *Object) Group() string {
	av := o.APIVersion()
	if i := strings.Index(av, "/"); i >= 0 {
		return av[:i]
	}
	return ""
}

// GroupKind returns "apps/Deployment" or "Service" for the core group.
func (o *Object) GroupKind() string {
	if g := o.Group(); g != "" {
		return g + "/" + o.Kind()
	}
	return o.Kind()
}

// Phase is a rendered phase with its objects.
type Phase struct {
	Name      string   `json:"name"`
	Order     int      `json:"order"`
	When      []string `json:"when"`
	Wait      string   `json:"wait"`
	Timeout   string   `json:"timeout,omitempty"`
	Cleanup   string   `json:"cleanup"`
	OnFailure string   `json:"onFailure"`
	Objects   []*Object
}

// Result is the output of a render.
type Result struct {
	Package     *manifest.Manifest
	Release     eval.Release
	KubeVersion string
	Phases      []*Phase
	Notes       string
	Warnings    []*diag.Diagnostic
	// InputDigest is sha256 over everything the render read: package files,
	// final values, release and kube profile. Equal digests mean equal
	// output (docs/02 "Determinism contract"), so it can key a render cache.
	InputDigest string
	// Schema is the package's compiled values schema.
	Schema *schema.Schema
	// Violations are the policy findings (empty with Request.SkipPolicy).
	Violations []policy.Violation
	// UserValues are the merged values the user gave (files, layers and
	// --set flags; no defaults), as release revisions store them.
	UserValues *values.Values
	// PackageRef is the pinned reference of a registry package
	// (oci://host/repo:tag@sha256:...), else Request.Package.
	PackageRef string
	// PackageDigest is the OCI manifest digest of a registry package, the
	// sha256 of an archive, or "" for a directory.
	PackageDigest string

	sensitive []schema.SensitiveValue
	locate    locator
	conv      *typed.Converter
	crds      *crd.Set
	// For Starlark policies: the profile, the frozen root values, and
	// the step budget and debug writer of the render.
	prof     *profile.Profile
	vals     starlark.Value
	maxSteps uint64
	debug    io.Writer

	maxOutput int
}

// checkSize enforces the serialized output limit.
func (r *Result) checkSize(n int) error {
	if r.maxOutput > 0 && n > r.maxOutput {
		d := diag.New("limits", fmt.Sprintf("serialized output is %d bytes, more than the limit of %d MiB", n, r.maxOutput>>20))
		d.Hint = "raise the limit with --max-output"
		return d
	}
	return nil
}

// Objects returns all objects in phase order.
func (r *Result) Objects() []*Object {
	var out []*Object
	for _, p := range r.Phases {
		out = append(out, p.Objects...)
	}
	return out
}

func stageErr(stage string, err error) error { return diag.Wrap(stage, err) }

// problemDiag converts a values/schema problem into a diagnostic.
func problemDiag(p schema.Problem) *diag.Diagnostic {
	d := diag.New("values", p.Message)
	if p.Warning {
		d.Severity = diag.Warning
	}
	if p.Path != "" {
		// `unknown key ".x"` already names the path.
		if d.Message == "unknown key" {
			d.Message = fmt.Sprintf("unknown key %q", values.DisplayPath(p.Path))
		} else {
			d.Message = values.DisplayPath(p.Path) + ": " + d.Message
		}
	}
	if p.HasSrc {
		d.Origin = p.Source.String()
	}
	return d
}

// Resource limit defaults (docs/04-starlark-runtime.md#resource-limits).
const (
	DefaultMaxObjects = 10_000
	DefaultMaxOutput  = 64 << 20
)

// Render runs the pure pipeline.
func Render(req Request) (*Result, error) {
	if req.MaxSteps > eval.MaxStepsCap {
		return nil, stageErr("limits", fmt.Errorf("--max-steps %d is above the cap of %d (10x the default)", req.MaxSteps, uint64(eval.MaxStepsCap)))
	}
	if req.MaxObjects <= 0 {
		req.MaxObjects = DefaultMaxObjects
	}
	if req.MaxOutput <= 0 {
		req.MaxOutput = DefaultMaxOutput
	}
	rs := req.Resolver
	if rs == nil {
		rs = &resolve.Resolver{}
	}
	tree, err := rs.Resolve(req.Context, req.Package)
	if err != nil {
		return nil, stageErr("package", err)
	}
	defer tree.Close()
	m := tree.Manifest()
	if m.Spec.Type == manifest.TypeLibrary {
		return nil, stageErr("package", fmt.Errorf("%s is a library package; only application packages can be rendered", m.Metadata.Name))
	}

	prof, err := resolveProfile(m, req)
	if err != nil {
		return nil, stageErr("profile", err)
	}
	// Every package in the tree must accept this piri and Kubernetes version.
	err = tree.Walk(func(n *resolve.Node) error {
		nm := n.Manifest()
		if err := nm.CheckPiriVersion(version.Version); err != nil {
			return stageErr("package", err)
		}
		if !req.SkipKubeVersionCheck {
			if err := nm.CheckKubeVersion(prof.Version); err != nil {
				if n.Parent != nil {
					err = fmt.Errorf("dependency %s: %w", n.Path, err)
				}
				return stageErr("profile", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	rel := eval.Release{Name: req.ReleaseName, Namespace: req.Namespace}
	if rel.Name == "" {
		rel.Name = m.Metadata.Name
	}
	if rel.Namespace == "" {
		rel.Namespace = "default"
	}

	ev, err := eval.New(eval.Options{Root: tree, Profile: prof, MaxSteps: req.MaxSteps, Debug: req.Debug})
	if err != nil {
		return nil, stageErr("package", err)
	}
	// CRD scopes drive namespace defaulting. The profile may be shared by
	// concurrent renders (library use), so extend a copy.
	prof = prof.Clone()
	ev.CRDs.Scopes(prof.AddScope)
	if req.Context != nil {
		stop := context.AfterFunc(req.Context, func() { ev.Thread().Cancel(context.Cause(req.Context).Error()) })
		defer stop()
	}

	merged, valueWarnings, err := collectValues(req)
	if err != nil {
		return nil, stageErr("values", err)
	}
	r := &renderer{req: req, ev: ev, prof: prof, memo: map[string]*DepResult{}}
	ev.DepRender = r.renderDep
	for _, w := range valueWarnings {
		d := diag.New("values", w.Message)
		d.Severity, d.Origin = diag.Warning, w.Source.String()
		r.warnings = append(r.warnings, d)
	}
	pr, err := r.evalPackage(ev.Root(), merged, rel)
	if err != nil {
		return nil, err
	}
	renderedCRDScopes(pr.phases, prof)
	// Transform.
	if err := transform.Validate(req.Transforms); err != nil {
		return nil, stageErr("transform", err)
	}
	if pr.phases, err = r.applyTransforms(pr.phases, rel, pr.frozen); err != nil {
		return nil, err
	}
	res := &Result{Package: m, Release: rel, KubeVersion: prof.Version.String(), Phases: pr.phases, Notes: pr.notes, Schema: pr.schema, UserValues: merged, maxOutput: req.MaxOutput}
	res.PackageRef, res.PackageDigest = req.Package, tree.Pkg.Digest
	if tree.Ref != "" {
		res.PackageRef, res.PackageDigest = tree.Ref, tree.Digest
	}
	if res.InputDigest, err = inputDigest(tree, pr.values, rel, prof, req.Transforms); err != nil {
		return nil, stageErr("package", err)
	}
	if n := len(res.Objects()); n > req.MaxObjects {
		d := diag.New("limits", fmt.Sprintf("the render produced %d objects, more than the limit of %d", n, req.MaxObjects))
		d.Hint = "raise the limit with --max-objects"
		return nil, d
	}
	warnings := append(r.warnings, ev.Warnings...)

	// Normalize.
	nw, err := normalize(res, prof, ev.CRDs, req.StrictKinds, ev.Locate)
	if err != nil {
		return nil, err
	}
	res.Warnings = append(warnings, nw...)
	res.Warnings = append(res.Warnings, sensitiveFlows(res, r.sensitive)...)
	res.Warnings = append(res.Warnings, generatedSecretWarnings(res)...)
	res.sensitive, res.locate, res.conv, res.crds = r.sensitive, ev.Locate, ev.Converter(), ev.CRDs
	res.prof, res.vals, res.maxSteps, res.debug = prof, pr.frozen, req.MaxSteps, req.Debug

	// Policy.
	if !req.SkipPolicy {
		vs, ds, err := res.Policy(req.Policy)
		if err != nil {
			return nil, err
		}
		res.Violations = vs
		var errs diag.List
		for _, d := range ds {
			if d.Severity == diag.Error {
				errs = append(errs, d)
			} else {
				res.Warnings = append(res.Warnings, d)
			}
		}
		if len(errs) > 0 {
			return nil, errs
		}
	}
	return res, nil
}

// Policy runs the policy rules (docs/06 "Policy") on the normalized
// objects and returns the violations, also as diagnostics.
func (res *Result) Policy(cfg *policy.Config) ([]policy.Violation, []*diag.Diagnostic, error) {
	if cfg != nil {
		if err := cfg.Validate(); err != nil {
			return nil, nil, stageErr("policy", err)
		}
	}
	objs := res.Objects()
	in := make([]policy.Object, len(objs))
	for i, o := range objs {
		in[i] = policy.Object{Data: o.Data, Ref: o.Ref(), Index: i}
	}
	var sens []string
	for _, s := range res.sensitive {
		sens = append(sens, s.Value)
	}
	vs := policy.Check(in, policy.Input{ReleaseNamespace: res.Release.Namespace, MultiNamespace: res.Package.Spec.MultiNamespace, Sensitive: sens, Config: cfg})
	custom, err := res.starlarkPolicy(cfg, objs)
	if err != nil {
		return nil, nil, err
	}
	if len(custom) > 0 {
		vs = append(vs, custom...)
		sort.SliceStable(vs, func(i, j int) bool {
			if vs[i].Object != vs[j].Object {
				return vs[i].Object < vs[j].Object
			}
			return vs[i].Rule < vs[j].Rule
		})
	}
	ds := make([]*diag.Diagnostic, len(vs))
	for i, v := range vs {
		o := objs[v.Object]
		d := diag.New("policy", fmt.Sprintf("%s %s: %s", v.Rule, o.Ref(), v.Message))
		if v.Level == policy.Warn {
			d.Severity = diag.Warning
		}
		if p, ok := o.fieldPos(v.Path); ok && res.locate != nil {
			// The part the finding is about was built on its own (a
			// Container(...) or {"name": ...}): point there, and say
			// where the object was built.
			d.Location, d.Excerpt = res.locate(p, "")
			if o.Pos.IsValid() {
				ol, _ := res.locate(o.Pos, "")
				d.Notes = append(d.Notes, "in the "+o.Kind()+" built at "+ol.String())
			}
		} else if o.Pos.IsValid() && res.locate != nil {
			d.Location, d.Excerpt = res.locate(o.Pos, "")
		} else if o.Origin() != "" {
			d.Origin = o.Origin()
		}
		ds[i] = d
	}
	return vs, ds, nil
}

// Sensitive returns the values marked sensitive (paths and string
// values, defaults included), for redacting stored values and output.
func (res *Result) Sensitive() []schema.SensitiveValue {
	return append([]schema.SensitiveValue(nil), res.sensitive...)
}

// renderer evaluates the packages of one render: the root, and each
// dependency its code renders through ctx.deps.
type renderer struct {
	req       Request
	ev        *eval.Evaluator
	prof      *profile.Profile
	memo      map[string]*DepResult
	warnings  []*diag.Diagnostic
	sensitive []schema.SensitiveValue
}

// pkgRender is the result of evaluating one package.
type pkgRender struct {
	phases []*Phase
	notes  string
	schema *schema.Schema
	values map[string]any // validated, defaulted values
	frozen starlark.Value // ctx.values
}

// evalPackage runs the values stage and main(ctx) of one package and
// flattens its output into phases (docs/02 "Pipeline": Values, Evaluate).
func (r *renderer) evalPackage(sc *eval.Scope, merged *values.Values, rel eval.Release) (*pkgRender, error) {
	ev := r.ev
	sch, validateFn, err := ev.Schema(sc)
	if err != nil {
		return nil, stageErr("schema", err)
	}
	applied := schema.Apply(sch, merged)
	for _, w := range applied.Warnings {
		w.Warning = true
		r.warnings = append(r.warnings, r.problemDiag(sc, w))
	}
	if len(applied.Errors) > 0 {
		var e diag.List
		for _, p := range applied.Errors {
			e = append(e, r.problemDiag(sc, p))
		}
		return nil, e
	}
	r.sensitive = append(r.sensitive, applied.SensitiveValues...)
	vals, err := schema.Freeze(sch, applied.Data, schema.FreezeOptions{Order: applied.Order, Reverse: r.req.ReverseMapOrder})
	if err != nil {
		return nil, stageErr("values", err)
	}
	if validateFn != nil {
		out, err := ev.Call(validateFn, vals)
		if err != nil {
			return nil, ev.Diagnose("values", err)
		}
		probs, err := schema.ParseValidateResult(out)
		if err != nil {
			return nil, stageErr("values", err)
		}
		if len(probs) > 0 {
			var e diag.List
			for _, p := range probs {
				if p.Path != "" {
					p.Source, p.HasSrc = merged.SourceOf(p.Path)
				}
				e = append(e, r.problemDiag(sc, p))
			}
			return nil, e
		}
	}

	// Evaluate.
	ctx := ev.NewCtxIn(sc, vals, rel)
	entry := sc.Manifest().Spec.Entrypoint
	globals, err := ev.LoadModuleIn(sc, entry)
	if err != nil {
		return nil, ev.Diagnose("eval", err)
	}
	mainFn, err := eval.RequireFunc(globals, sc.Filename(entry), "main")
	if err != nil {
		return nil, stageErr("eval", err)
	}
	out, err := ev.Call(mainFn, ctx)
	if err != nil {
		return nil, ev.Diagnose("eval", err)
	}
	out.Freeze()
	pr := &pkgRender{schema: sch, values: applied.Data, frozen: vals}
	if pr.phases, err = flatten(out, r.objectSource, ev.DictPos); err != nil {
		return nil, stageErr("eval", err)
	}
	installCRDs(sc, &pr.phases)
	if n := countObjects(pr.phases); n > r.req.MaxObjects {
		what := "the render produced"
		if !sc.IsRoot() {
			what = "dependency " + sc.Label + " rendered"
		}
		d := diag.New("limits", fmt.Sprintf("%s %d objects, more than the limit of %d", what, n, r.req.MaxObjects))
		d.Hint = "raise the limit with --max-objects"
		return nil, d
	}
	if notesFn, ok := globals["notes"]; ok {
		n, err := ev.Call(notesFn, ctx)
		if err != nil {
			return nil, ev.Diagnose("eval", err)
		}
		s, ok := n.(starlark.String)
		if !ok && n != starlark.None {
			return nil, stageErr("eval", fmt.Errorf("%s: notes(ctx) must return a string, got %s", sc.Filename(entry), n.Type()))
		}
		pr.notes = string(s)
	}
	return pr, nil
}

// objectSource describes where an object was built: the package label
// (empty for the root package) and "file:line:col".
func (r *renderer) objectSource(p syntax.Position) (pkg, src string) {
	if !p.IsValid() {
		return "", ""
	}
	loc := r.ev.Loc(p)
	return loc.Package, fmt.Sprintf("%s:%d:%d", loc.File, loc.Line, loc.Col)
}

// problemDiag converts a values problem into a diagnostic, noting the
// dependency it belongs to.
func (r *renderer) problemDiag(sc *eval.Scope, p schema.Problem) *diag.Diagnostic {
	d := problemDiag(p)
	if !sc.IsRoot() {
		d.Notes = append(d.Notes, fmt.Sprintf("in the values of dependency %s (%s)", sc.Node.Path, sc.Label))
	}
	return d
}

func countObjects(phases []*Phase) int {
	n := 0
	for _, p := range phases {
		n += len(p.Objects)
	}
	return n
}

func resolveProfile(m *manifest.Manifest, req Request) (*profile.Profile, error) {
	if req.Profile != nil {
		return req.Profile, nil
	}
	if req.ProfileFile != "" {
		if req.KubeVersion != "" {
			return nil, fmt.Errorf("--profile and --kube-version are mutually exclusive")
		}
		data, err := os.ReadFile(req.ProfileFile)
		if err != nil {
			return nil, err
		}
		var f profile.File
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(&f); err != nil {
			return nil, fmt.Errorf("%s: %v", req.ProfileFile, err)
		}
		p, err := profile.FromFile(&f, req.APIVersions)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", req.ProfileFile, err)
		}
		return p, nil
	}
	v := req.KubeVersion
	if v == "" {
		v = m.Spec.Kube.DefaultProfile
	}
	if v == "" {
		avail := kubedata.Available()
		v = avail[len(avail)-1]
	}
	return profile.New(v, req.APIVersions)
}

func collectValues(req Request) (*values.Values, []values.Warning, error) {
	merged := values.New()
	var warnings []values.Warning
	for _, f := range req.ValuesFiles {
		v, err := values.LoadFile(f)
		if err != nil {
			return nil, nil, err
		}
		warnings = append(warnings, v.Warnings...)
		merged.Merge(v)
	}
	for _, l := range req.Layers {
		merged.Merge(l)
	}
	for _, s := range req.Sets {
		v, err := values.ParseSet(s.Kind, s.Arg)
		if err != nil {
			return nil, nil, err
		}
		merged.Merge(v)
	}
	return merged, warnings, nil
}

// renderedCRDScopes gives the kinds of CRDs in the output a scope, so
// custom resources rendered next to their CRD (outside crds.install) get
// the release namespace, in transform targets and in Normalize. Scopes
// the profile already knows win.
func renderedCRDScopes(phases []*Phase, prof *profile.Profile) {
	for _, ph := range phases {
		for _, o := range ph.Objects {
			if o.Kind() != "CustomResourceDefinition" || o.Group() != "apiextensions.k8s.io" {
				continue
			}
			c, err := crd.Parse(o.Data)
			if err != nil {
				continue // reported by Normalize's validation
			}
			for _, v := range c.Versions {
				av := c.Group + "/" + v.Name
				if _, known := prof.Scope(av, c.Kind); !known {
					prof.AddScope(av, c.Kind, c.Namespaced)
				}
			}
		}
	}
}
