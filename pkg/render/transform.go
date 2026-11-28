package render

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
	"k8s.io/apimachinery/pkg/util/strategicpatch"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/transform"
)

// patchMeta is the strategic merge metadata of a kind: the target minor's
// built-in type, else the type of a CRD the tree knows.
func (r *renderer) patchMeta(apiVersion, kind string) strategicpatch.LookupPatchMeta {
	g := types.GVK{Kind: kind, Version: apiVersion}
	if i := strings.LastIndex(apiVersion, "/"); i >= 0 {
		g.Group, g.Version = apiVersion[:i], apiVersion[i+1:]
	}
	if td := r.prof.Bundle.ForGVK(g); td != nil {
		return types.PatchMeta(r.prof.Bundle, td, false)
	}
	if r.ev.CRDs != nil {
		if td := r.ev.CRDs.ForGVK(g); td != nil {
			return types.PatchMeta(nil, td, true)
		}
	}
	return nil
}

// applyTransforms runs the release transforms on the assembled result,
// before Normalize (docs/06 "Release transforms").
func (r *renderer) applyTransforms(phases []*Phase, rel eval.Release, vals starlark.Value) ([]*Phase, error) {
	ts := r.req.Transforms
	if len(ts) == 0 {
		return phases, nil
	}
	byName := map[string]*Phase{}
	var objs []*transform.Object
	for _, p := range phases {
		byName[p.Name] = p
		for _, o := range p.Objects {
			// Normalize adds ownership labels and annotations to every
			// object, so the maps exist in the output anyway. Creating
			// them now lets JSON patches add to them (docs/06 example 2).
			md, _ := o.Data["metadata"].(map[string]any)
			if md == nil {
				md = map[string]any{}
				o.Data["metadata"] = md
			}
			for _, k := range []string{"labels", "annotations"} {
				if _, ok := md[k].(map[string]any); !ok {
					md[k] = map[string]any{}
				}
			}
			objs = append(objs, &transform.Object{Data: o.Data, Phase: p.Name, Source: sourceAlias(o), Orig: o})
		}
	}
	env := transform.Env{
		Namespace: func(o *transform.Object) string { return r.effectiveNamespace(o.Data, rel.Namespace) },
		Starlark: func(i int, s *transform.Starlark, in []*transform.Object) ([]*transform.Object, error) {
			return r.starlarkTransform(i, s, in, byName, rel, vals)
		},
		PatchMeta: r.patchMeta,
	}
	out, err := transform.Apply(ts, objs, env)
	if err != nil {
		var te *transform.Error
		if errors.As(err, &te) {
			return nil, diag.New("transform", te.Error())
		}
		return nil, err
	}
	// Regroup by phase, keeping phase order and object order.
	for _, p := range phases {
		p.Objects = nil
	}
	order := append([]*Phase{}, phases...)
	for _, o := range out {
		p := byName[o.Phase]
		if p == nil {
			p = newPhase(o.Phase)
			byName[o.Phase] = p
			order = append(order, p)
		}
		obj, _ := o.Orig.(*Object)
		if obj == nil {
			return nil, fmt.Errorf("transform: object %v lost its origin", o.Data["kind"])
		}
		obj.Data, obj.Phase = o.Data, p.Name
		p.Objects = append(p.Objects, obj)
	}
	kept := order[:0]
	for _, p := range order {
		if len(p.Objects) > 0 {
			kept = append(kept, p)
		}
	}
	return kept, nil
}

func newPhase(name string) *Phase {
	order := eval.OrderMain
	if name == eval.PhaseCRDs {
		order = eval.OrderCRDs
	}
	d := eval.DefaultPhase(name, order)
	return &Phase{Name: d.Name, Order: d.Order, When: d.When, Wait: d.Wait, Cleanup: d.Cleanup, OnFailure: d.OnFailure}
}

// sourceAlias is the dependency alias an object came from ("" for the
// root), from its piri.dev/source annotation (<alias>@<version>).
func sourceAlias(o *Object) string {
	s, ok := annotation(o, AnnotationSource)
	if !ok {
		return ""
	}
	if i := strings.LastIndex(s, "@"); i > 0 {
		return s[:i]
	}
	return s
}

// effectiveNamespace is the namespace Normalize will give an object.
func (r *renderer) effectiveNamespace(data map[string]any, releaseNS string) string {
	md, _ := data["metadata"].(map[string]any)
	ns, _ := md["namespace"].(string)
	if ns != "" {
		return ns
	}
	av, _ := data["apiVersion"].(string)
	kind, _ := data["kind"].(string)
	if namespaced, known := r.prof.Scope(av, kind); known && namespaced {
		return releaseNS
	}
	return ""
}

// identity is group/kind/namespace/name with the defaulted namespace.
func (r *renderer) identity(data map[string]any, releaseNS string) string {
	o := &Object{Data: data}
	return o.GroupKind() + " " + r.effectiveNamespace(data, releaseNS) + "/" + o.Name()
}

// starlarkTransform calls transform(objs, ctx, args) (docs/06 "Starlark
// transforms") on the render's thread, so it shares the step budget.
func (r *renderer) starlarkTransform(i int, s *transform.Starlark, in []*transform.Object, phases map[string]*Phase, rel eval.Release, vals starlark.Value) ([]*transform.Object, error) {
	ev := r.ev
	fail := func(err error) error {
		return diag.New("transform", fmt.Sprintf("transforms[%d] (starlark %s): %v", i, s.File, err))
	}
	sc, err := ev.AddExternal("transform."+strconv.Itoa(i), s.File, s.Sources, nil)
	if err != nil {
		return nil, fail(err)
	}
	globals, err := ev.LoadExternal(sc)
	if err != nil {
		return nil, ev.Diagnose("transform", err)
	}
	fn, err := eval.RequireFunc(globals, s.File, s.FunctionName())
	if err != nil {
		return nil, fail(err)
	}
	dr := &DepResult{conv: ev.Converter(), crds: ev.CRDs}
	list := make([]starlark.Value, len(in))
	byID := map[string]*transform.Object{}
	for j, o := range in {
		obj := o.Orig.(*Object)
		cp := &Object{Data: o.Data, Pos: obj.Pos}
		v, err := dr.typedCopy(cp)
		if err != nil {
			return nil, fail(err)
		}
		list[j] = v
		if id := r.identity(o.Data, rel.Namespace); byID[id] == nil {
			byID[id] = o
		}
	}
	args, err := argsValue(s.Args)
	if err != nil {
		return nil, fail(err)
	}
	ctx := ev.ExternalCtx(vals, rel)
	res, err := ev.Call(fn, starlark.NewList(list), ctx, args)
	if err != nil {
		return nil, ev.Diagnose("transform", err)
	}
	res.Freeze()
	seq, ok := res.(starlark.Indexable)
	if _, isStr := res.(starlark.String); !ok || isStr {
		return nil, fail(fmt.Errorf("%s() must return a list of objects, got %s", s.FunctionName(), res.Type()))
	}
	var out []*transform.Object
	used := map[*Object]bool{}
	for j := 0; j < seq.Len(); j++ {
		v := seq.Index(j)
		if v == starlark.None {
			continue
		}
		var pos syntax.Position
		switch x := v.(type) {
		case *typed.Object:
			if x.Def().GVK == nil {
				return nil, fail(fmt.Errorf("[%d]: %s is not a top-level Kubernetes kind", j, x.TypeName()))
			}
			pos = x.Pos
		case *starlark.Dict:
			pos, _ = ev.DictPos(x)
		default:
			return nil, fail(fmt.Errorf("[%d]: want a Kubernetes object or dict, got %s", j, v.Type()))
		}
		p, err := typed.ToPlain(v)
		if err != nil {
			return nil, fail(fmt.Errorf("[%d]: %v", j, err))
		}
		data := p.(map[string]any)
		if _, ok := data["apiVersion"].(string); !ok {
			return nil, fail(fmt.Errorf("[%d]: object has no apiVersion", j))
		}
		if _, ok := data["kind"].(string); !ok {
			return nil, fail(fmt.Errorf("[%d]: object has no kind", j))
		}
		if prev := byID[r.identity(data, rel.Namespace)]; prev != nil {
			// Same identity as an input: keep its phase and origin. A
			// second object with that identity is a copy (Normalize then
			// reports the duplicate).
			orig := prev.Orig.(*Object)
			if used[orig] {
				orig = orig.clone()
			}
			used[orig] = true
			out = append(out, &transform.Object{Data: data, Phase: prev.Phase, Source: prev.Source, Orig: orig})
			continue
		}
		obj := &Object{Data: data, Pos: pos, Typed: true}
		// Not built by a package: the origin is the transform file
		// ("# Source: transform transforms/sidecar.star:10:15").
		_, obj.Source = r.objectSource(pos)
		obj.Package = "transform"
		phase, err := newObjectPhase(data, phases)
		if err != nil {
			return nil, fail(fmt.Errorf("[%d]: %v", j, err))
		}
		out = append(out, &transform.Object{Data: data, Phase: phase, Orig: obj})
	}
	return out, nil
}

// newObjectPhase places an object a transform created: the phase its
// piri.dev/phase annotation names (one the render has), else crds for
// CRDs and main for everything else, as Flatten does.
func newObjectPhase(data map[string]any, phases map[string]*Phase) (string, error) {
	if s, ok := annotation(&Object{Data: data}, AnnotationPhase); ok && s != "" {
		if phases[s] == nil && s != eval.PhaseMain && s != eval.PhaseCRDs {
			return "", fmt.Errorf("%s names phase %q, which the render doesn't have", AnnotationPhase, s)
		}
		return s, nil
	}
	if data["apiVersion"] == "apiextensions.k8s.io/v1" && data["kind"] == "CustomResourceDefinition" {
		return eval.PhaseCRDs, nil
	}
	return eval.PhaseMain, nil
}

// argsValue converts a transform's args into a frozen struct (args.image);
// nested values are plain dicts and lists.
func argsValue(args map[string]any) (starlark.Value, error) {
	d := starlark.StringDict{}
	for k, v := range args {
		sv, err := typed.FromPlain(v)
		if err != nil {
			return nil, fmt.Errorf("args.%s: %v", k, err)
		}
		d[k] = sv
	}
	st := starlarkstruct.FromStringDict(starlark.String("args"), d)
	st.Freeze()
	return st, nil
}
