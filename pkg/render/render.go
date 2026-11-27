// Package render runs the pure half of the piri pipeline:
// package + values + kube profile -> normalized, ordered objects.
package render

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/schema"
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

	PackageDir  string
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

	MaxSteps uint64 // default eval.DefaultMaxSteps, at most eval.MaxStepsCap
	// MaxObjects bounds the number of rendered objects (default DefaultMaxObjects).
	MaxObjects int
	// MaxOutput bounds the serialized output in bytes (default DefaultMaxOutput).
	MaxOutput int
	Debug     io.Writer
}

// Object is one rendered object.
type Object struct {
	Data   map[string]any
	Phase  string
	Source string          // "main.star:12:20", or "" if unknown
	Pos    syntax.Position // where the object was built, if known
	Typed  bool            // validated against a known schema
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
	pkg, err := pkgsrc.Open(req.PackageDir)
	if err != nil {
		return nil, stageErr("package", err)
	}
	defer pkg.Close()
	m := pkg.Manifest
	if err := m.CheckPiriVersion(version.Version); err != nil {
		return nil, stageErr("package", err)
	}
	if m.Spec.Type == manifest.TypeLibrary {
		return nil, stageErr("package", fmt.Errorf("%s is a library package; only application packages can be rendered", m.Metadata.Name))
	}

	prof, err := resolveProfile(m, req)
	if err != nil {
		return nil, stageErr("profile", err)
	}
	if !req.SkipKubeVersionCheck {
		if err := m.CheckKubeVersion(prof.Version); err != nil {
			return nil, stageErr("profile", err)
		}
	}

	rel := eval.Release{Name: req.ReleaseName, Namespace: req.Namespace}
	if rel.Name == "" {
		rel.Name = m.Metadata.Name
	}
	if rel.Namespace == "" {
		rel.Namespace = "default"
	}

	crds, err := loadCRDs(pkg)
	if err != nil {
		return nil, stageErr("package", err)
	}

	ev := eval.New(eval.Options{Package: pkg, Profile: prof, MaxSteps: req.MaxSteps, Debug: req.Debug})
	if req.Context != nil {
		stop := context.AfterFunc(req.Context, func() { ev.Thread().Cancel(context.Cause(req.Context).Error()) })
		defer stop()
	}

	// Values.
	sch, validateFn, err := loadSchema(ev, pkg)
	if err != nil {
		return nil, stageErr("schema", err)
	}
	merged, valueWarnings, err := collectValues(req)
	if err != nil {
		return nil, stageErr("values", err)
	}
	applied := schema.Apply(sch, merged)
	var warnings []*diag.Diagnostic
	for _, w := range valueWarnings {
		d := diag.New("values", w.Message)
		d.Severity, d.Origin = diag.Warning, w.Source.String()
		warnings = append(warnings, d)
	}
	for _, w := range applied.Warnings {
		w.Warning = true
		warnings = append(warnings, problemDiag(w))
	}
	if len(applied.Errors) > 0 {
		var e diag.List
		for _, p := range applied.Errors {
			e = append(e, problemDiag(p))
		}
		return nil, e
	}
	vals, err := schema.Freeze(sch, applied.Data, schema.FreezeOptions{Order: applied.Order, Reverse: req.ReverseMapOrder})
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
				e = append(e, problemDiag(p))
			}
			return nil, e
		}
	}

	// Evaluate.
	ctx := ev.NewCtx(vals, rel)
	entry := m.Spec.Entrypoint
	globals, err := ev.LoadModule(entry)
	if err != nil {
		return nil, ev.Diagnose("eval", err)
	}
	mainFn, err := eval.RequireFunc(globals, entry, "main")
	if err != nil {
		return nil, stageErr("eval", err)
	}
	out, err := ev.Call(mainFn, ctx)
	if err != nil {
		return nil, ev.Diagnose("eval", err)
	}
	out.Freeze()
	res := &Result{Package: m, Release: rel, KubeVersion: prof.Version.String(), maxOutput: req.MaxOutput}
	if res.Phases, err = flatten(out, ev.DictPos); err != nil {
		return nil, stageErr("eval", err)
	}
	res.Schema = sch
	if res.InputDigest, err = inputDigest(pkg, applied.Data, rel, prof); err != nil {
		return nil, stageErr("package", err)
	}
	applyCRDs(res, prof, crds)
	if n := len(res.Objects()); n > req.MaxObjects {
		d := diag.New("limits", fmt.Sprintf("the render produced %d objects, more than the limit of %d", n, req.MaxObjects))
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
			return nil, stageErr("eval", fmt.Errorf("notes(ctx) must return a string, got %s", n.Type()))
		}
		res.Notes = string(s)
	}
	warnings = append(warnings, ev.Warnings...)

	// Normalize.
	nw, err := normalize(res, prof, req.StrictKinds, ev.Locate)
	if err != nil {
		return nil, err
	}
	res.Warnings = append(warnings, nw...)
	res.Warnings = append(res.Warnings, sensitiveFlows(res, applied.SensitiveValues)...)
	res.Warnings = append(res.Warnings, generatedSecretWarnings(res)...)
	return res, nil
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

func loadSchema(ev *eval.Evaluator, pkg *pkgsrc.Package) (*schema.Schema, starlark.Value, error) {
	file := pkg.Manifest.Spec.Values.Schema
	if file == "" {
		if !pkg.Exists("schema.star") {
			return schema.Open(), nil, nil
		}
		file = "schema.star"
	}
	if strings.HasSuffix(file, ".json") {
		return nil, nil, fmt.Errorf("%s: JSON Schema values files are not supported yet (planned for M2); use schema.star", file)
	}
	globals, err := ev.LoadModule(file)
	if err != nil {
		return nil, nil, ev.Diagnose("schema", err)
	}
	sv, ok := globals["schema"]
	if !ok {
		return nil, nil, fmt.Errorf("%s must define a global named `schema`", file)
	}
	sch, err := schema.FromStarlark(sv)
	if err != nil {
		return nil, nil, err
	}
	var validateFn starlark.Value
	if v, ok := globals["validate"]; ok {
		if _, ok := v.(starlark.Callable); !ok {
			return nil, nil, fmt.Errorf("%s: validate must be a function", file)
		}
		validateFn = v
	}
	return sch, validateFn, nil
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
