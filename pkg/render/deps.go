package render

import (
	"fmt"
	"path"

	"go.starlark.net/starlark"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/startype"
	"piri.dev/piri/pkg/values"
)

// AnnotationSource marks every object rendered by a dependency with
// "<alias>@<version>" (docs/06 "Rendering dependencies").
const AnnotationSource = "piri.dev/source"

// renderDep implements ctx.deps.<alias>.render(values =, name =). It is
// pure and memoized for identical arguments.
func (r *renderer) renderDep(thread *starlark.Thread, dep *eval.Scope, vals starlark.Value, rel eval.Release) (starlark.Value, error) {
	where := "values passed to ctx.deps." + dep.Alias() + ".render()"
	if thread.CallStackDepth() > 1 {
		loc := r.ev.Loc(thread.CallFrame(1).Pos)
		where += " at " + loc.String()
	}
	layer, err := ValuesFromStarlark(vals, where)
	if err != nil {
		return nil, err
	}
	var key string

	key, err = canon.JSON(map[string]any{"dep": dep.Node.Path, "release": rel.Name, "values": layer.Data})
	if err != nil {
		return nil, err
	}
	if res, ok := r.memo[key]; ok {
		return res, nil
	}
	var pr *pkgRender
	if dep.Node.IsChart() {
		pr, err = r.renderChart(dep, layer, rel)
	} else {
		pr, err = r.evalPackage(dep, layer, rel)
	}
	if err != nil {
		return nil, err
	}
	source := dep.Alias() + "@" + dep.Manifest().Metadata.Version
	seen := map[*Object]bool{}
	for _, ph := range pr.phases {
		for _, o := range ph.Objects {
			if seen[o] {
				continue
			}
			seen[o] = true
			md, _ := o.Data["metadata"].(map[string]any)
			if md == nil {
				md = map[string]any{}
				o.Data["metadata"] = md
			}
			ann, _ := md["annotations"].(map[string]any)
			if ann == nil {
				ann = map[string]any{}
				md["annotations"] = ann
			}
			if _, set := ann[AnnotationSource]; !set {
				ann[AnnotationSource] = source
			}
			// Each dependency level prefixes its alias: objects of redis's
			// own dependency common end up as "redis/common".
			o.AliasPath = path.Join(dep.Alias(), o.AliasPath)
		}
	}
	res := &DepResult{label: dep.Label, conv: r.ev.Converter(), crds: r.ev.CRDs, phases: pr.phases, notes: pr.notes, source: r.objectSource}
	r.memo[key] = res
	return res, nil
}

// recordOrder records the key order of every mapping inside a Starlark
// value, keyed like values.Values.Order.
func recordOrder(v starlark.Value, path string, order map[string][]string) {
	switch x := v.(type) {
	case starlark.String, starlark.Bytes, starlark.NoneType:
		return
	case starlark.IterableMapping:
		var keys []string
		for _, kv := range x.Items() {
			k, ok := kv[0].(starlark.String)
			if !ok || kv[1] == starlark.None {
				continue
			}
			keys = append(keys, string(k))
			recordOrder(kv[1], values.Key(path, string(k)), order)
		}
		order[path] = keys
	case starlark.Indexable:
		for i := 0; i < x.Len(); i++ {
			recordOrder(x.Index(i), values.Index(path, i), order)
		}
	}
}

// DepResult is a RenderResult value: the phases of a rendered dependency
// (from ctx.deps.<alias>.render()) or of a test render (t.render()).
// It is immutable; filter and map return new results.
type DepResult struct {
	label  string
	conv   *typed.Converter
	crds   *crd.Set
	phases []*Phase
	notes  string
	source sourceFunc
	// Result is the full render for t.render() results.
	Result *Result
}

var (
	_ starlark.HasAttrs = (*DepResult)(nil)
)

// Value wraps a full render result as a Starlark RenderResult (t.render()).
func (res *Result) Value() *DepResult {
	return &DepResult{label: res.Package.Metadata.Name + "@" + res.Package.Metadata.Version, conv: res.conv, crds: res.crds, phases: res.Phases, notes: res.Notes, Result: res}
}

// ValuesFromStarlark converts a Starlark dict or values struct into a
// values layer, keeping dict key order. src names where it came from.
func ValuesFromStarlark(v starlark.Value, src string) (*values.Values, error) {
	layer := values.New()
	if v == starlark.None {
		return layer, nil
	}
	// None unsets a value, like null in a values file.
	p, err := typed.ToPlainValues(v)
	if err != nil {
		return nil, fmt.Errorf("values: %v", err)
	}
	m, ok := p.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("values must be a dict or values struct, got %s", v.Type())
	}
	layer.Data = m
	recordOrder(v, "", layer.Order)
	layer.Prov[""] = values.Source{Flag: src}
	return layer, nil
}

// Phases returns the result's phases.
func (d *DepResult) Phases() []*Phase { return d.phases }

func (d *DepResult) String() string {
	return fmt.Sprintf("RenderResult(%s, %d objects)", d.label, countObjects(d.phases))
}
func (d *DepResult) Type() string { return "RenderResult" }

// StarlarkType reports RenderResult.
func (d *DepResult) StarlarkType() types.Type { return eval.RenderResultType }
func (d *DepResult) Freeze()                  {}
func (d *DepResult) Truth() starlark.Bool     { return starlark.True }
func (d *DepResult) Hash() (uint32, error)    { return 0, fmt.Errorf("unhashable type: RenderResult") }

func (d *DepResult) AttrNames() []string {
	return []string{"filter", "find", "map", "notes", "objects", "phases"}
}

func (d *DepResult) Attr(name string) (starlark.Value, error) {
	switch name {
	case "notes":
		return starlark.String(d.notes), nil
	case "objects":
		return starlark.NewBuiltin("objects", d.objects), nil
	case "phases":
		return starlark.NewBuiltin("phases", d.phasesFn), nil
	case "filter":
		return starlark.NewBuiltin("filter", d.filter), nil
	case "map":
		return starlark.NewBuiltin("map", d.mapFn), nil
	case "find":
		return starlark.NewBuiltin("find", d.find), nil
	}
	return nil, nil // starlark reports "has no .x field or method"
}

// typedCopy returns a mutable typed copy of a rendered object (a dict for
// kinds without a schema).
func (d *DepResult) typedCopy(o *Object) (starlark.Value, error) {
	g := objectGVK(o)
	def := d.conv.Bundle.ForGVK(g)
	if def == nil && d.crds != nil {
		def = d.crds.ForGVK(g)
	}
	if def == nil {
		return typed.FromPlain(o.Data)
	}
	t, err := d.conv.FromPlain(def, o.Data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", o.Ref(), err)
	}
	t.SetPos(o.Pos)
	return t, nil
}

func (d *DepResult) objects(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	var out []starlark.Value
	for _, p := range d.phases {
		for _, o := range p.Objects {
			v, err := d.typedCopy(o)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
	}
	return starlark.NewList(out), nil
}

func (d *DepResult) phasesFn(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	var out []starlark.Value
	for _, p := range d.phases {
		var objs []starlark.Value
		for _, o := range p.Objects {
			v, err := d.typedCopy(o)
			if err != nil {
				return nil, err
			}
			objs = append(objs, v)
		}
		when := make([]starlark.Value, len(p.When))
		for i, w := range p.When {
			when[i] = starlark.String(w)
		}
		out = append(out, startype.NewResultValue(eval.PhaseInfoType, "phase", starlark.StringDict{
			"name":       starlark.String(p.Name),
			"order":      starlark.MakeInt(p.Order),
			"when":       starlark.NewList(when),
			"wait":       starlark.String(p.Wait),
			"timeout":    starlark.String(p.Timeout),
			"cleanup":    starlark.String(p.Cleanup),
			"on_failure": starlark.String(p.OnFailure),
			"objects":    starlark.NewList(objs),
		}))
	}
	return starlark.NewList(out), nil
}

// derive returns a result with new phases (same options, new objects).
func (d *DepResult) derive(fn func(p *Phase, o *Object) ([]*Object, error)) (*DepResult, error) {
	nd := *d
	nd.Result = nil
	nd.phases = nil
	for _, p := range d.phases {
		np := *p
		np.Objects = nil
		for _, o := range p.Objects {
			objs, err := fn(p, o)
			if err != nil {
				return nil, err
			}
			np.Objects = append(np.Objects, objs...)
		}
		nd.phases = append(nd.phases, &np)
	}
	return &nd, nil
}

func (d *DepResult) filter(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn starlark.Callable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &fn); err != nil {
		return nil, err
	}
	return d.derive(func(_ *Phase, o *Object) ([]*Object, error) {
		v, err := d.typedCopy(o)
		if err != nil {
			return nil, err
		}
		v.Freeze()
		keep, err := starlark.Call(thread, fn, starlark.Tuple{v}, nil)
		if err != nil {
			return nil, err
		}
		if keep.Truth() {
			return []*Object{o}, nil
		}
		return nil, nil
	})
}

func (d *DepResult) mapFn(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn starlark.Callable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &fn); err != nil {
		return nil, err
	}
	return d.derive(func(p *Phase, o *Object) ([]*Object, error) {
		v, err := d.typedCopy(o)
		if err != nil {
			return nil, err
		}
		out, err := starlark.Call(thread, fn, starlark.Tuple{v}, nil)
		if err != nil {
			return nil, err
		}
		if out == starlark.None {
			return nil, nil
		}
		out.Freeze()
		f := &flattener{phases: map[string]*Phase{}, source: d.source}
		tmp := &Phase{Name: p.Name}
		if err := f.add(out, tmp, b.Name()+"()", false); err != nil {
			return nil, err
		}
		for _, n := range tmp.Objects {
			if !n.Pos.IsValid() {
				n.Pos, n.Package, n.Source = o.Pos, o.Package, o.Source
			}
			n.AliasPath = o.AliasPath
			// The same object, changed: keep what a Helm chart attached.
			if n.GroupKind() == o.GroupKind() && n.Name() == o.Name() && n.Namespace() == o.Namespace() {
				n.Weight, n.Generated = o.Weight, o.Generated
			}
			// Replacements still come from the dependency.
			if src, ok := annotation(o, AnnotationSource); ok {
				setAnnotationIfAbsent(n, AnnotationSource, src)
			}
		}
		return tmp.Objects, nil
	})
}

func (d *DepResult) find(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var kind, name, namespace string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "kind?", &kind, "name?", &name, "namespace?", &namespace); err != nil {
		return nil, err
	}
	for _, p := range d.phases {
		for _, o := range p.Objects {
			if (kind == "" || o.Kind() == kind) && (name == "" || o.Name() == name) && (namespace == "" || o.Namespace() == namespace) {
				return d.typedCopy(o)
			}
		}
	}
	return starlark.None, nil
}

func annotation(o *Object, key string) (string, bool) {
	md, _ := o.Data["metadata"].(map[string]any)
	ann, _ := md["annotations"].(map[string]any)
	s, ok := ann[key].(string)
	return s, ok
}

func setAnnotationIfAbsent(o *Object, key, val string) {
	md, _ := o.Data["metadata"].(map[string]any)
	if md == nil {
		md = map[string]any{}
		o.Data["metadata"] = md
	}
	ann, _ := md["annotations"].(map[string]any)
	if ann == nil {
		ann = map[string]any{}
		md["annotations"] = ann
	}
	if _, ok := ann[key]; !ok {
		ann[key] = val
	}
}
