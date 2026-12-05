package testing

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/eval"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/startype"
	"piri.dev/piri/pkg/transform"
)

// tValue is the `t` argument of test functions (docs/10 "t API").
type tValue struct {
	run     *testRun
	members starlark.StringDict
	typ     types.Type // the package's T
}

// testRun is one test function at one Kubernetes version.
type testRun struct {
	runner  *Runner
	file    string // "tests/main_test.star"
	test    string
	version string // "" for the default profile
	snaps   *snapshotSet
}

// assertionError is a failed assertion (as opposed to an evaluation error).
type assertionError struct{ msg string }

func (e *assertionError) Error() string { return e.msg }

func newT(run *testRun, m *manifest.Manifest, typ types.Type) *tValue {
	t := &tValue{run: run, typ: typ}
	b := func(name string, fn func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)) *starlark.Builtin {
		return starlark.NewBuiltin("t."+name, fn)
	}
	t.members = starlark.StringDict{
		"render":   b("render", t.render),
		"eq":       b("eq", t.eq(true)),
		"ne":       b("ne", t.eq(false)),
		"true":     b("true", t.truth),
		"contains": b("contains", t.contains),
		"fails":    b("fails", t.fails),
		"snapshot": b("snapshot", t.snapshot),
		"policy":   b("policy", t.policy),
		"package": startype.NewRecordValue(eval.PackageInfoType, "package", starlark.StringDict{
			"name":        starlark.String(m.Metadata.Name),
			"version":     starlark.String(m.Metadata.Version),
			"app_version": starlark.String(m.Spec.AppVersion),
		}, nil),
	}
	t.members.Freeze()
	return t
}

func (t *tValue) String() string { return "t(" + t.run.test + ")" }
func (t *tValue) Type() string   { return "test" }

// StarlarkType reports T.
func (t *tValue) StarlarkType() types.Type { return t.typ }
func (t *tValue) Freeze()                  {}
func (t *tValue) Truth() starlark.Bool     { return starlark.True }
func (t *tValue) Hash() (uint32, error)    { return 0, fmt.Errorf("unhashable type: test") }
func (t *tValue) AttrNames() []string      { return t.members.Keys() }
func (t *tValue) Attr(name string) (starlark.Value, error) {
	if v, ok := t.members[name]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("t has no .%s%s", name, typed.Hint(name, t.members.Keys()))
}

// render runs the full pure pipeline (docs/10): values, evaluation,
// dependencies and Normalize. Policy runs on request (t.policy).
func (t *tValue) render(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		vals, name, namespace, kube, apis, transforms starlark.Value = starlark.None, starlark.None, starlark.None, starlark.None, starlark.None, starlark.None
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "values?", &vals, "name?", &name, "namespace?", &namespace,
		"kube_version?", &kube, "api_versions?", &apis, "transforms?", &transforms); err != nil {
		return nil, err
	}
	req := t.run.runner.request(t.run.version)
	if transforms != starlark.None {
		ts, err := t.transforms(transforms)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		req.Transforms = ts
	}
	layer, err := render.ValuesFromStarlark(vals, "values passed to t.render()")
	if err != nil {
		return nil, fmt.Errorf("%s: %v", b.Name(), err)
	}
	req.Layers = append(req.Layers, layer)
	for _, a := range []struct {
		v   starlark.Value
		dst *string
		arg string
	}{{name, &req.ReleaseName, "name"}, {namespace, &req.Namespace, "namespace"}, {kube, &req.KubeVersion, "kube_version"}} {
		switch x := a.v.(type) {
		case starlark.NoneType:
		case starlark.String:
			*a.dst = string(x)
		default:
			return nil, fmt.Errorf("%s: %s must be a string, got %s", b.Name(), a.arg, a.v.Type())
		}
	}
	if apis != starlark.None {
		p, err := typed.ToPlain(apis)
		xs, ok := p.([]any)
		if err != nil || !ok {
			return nil, fmt.Errorf("%s: api_versions must be a list of strings", b.Name())
		}
		req.APIVersions = nil
		for _, x := range xs {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("%s: api_versions must be a list of strings", b.Name())
			}
			req.APIVersions = append(req.APIVersions, s)
		}
	}
	res, err := render.Render(req)
	if err != nil {
		return nil, err
	}
	return res.Value(), nil
}

// transforms converts t.render(transforms =) (a list of dicts in the
// Release file's spec.transforms shape) into transforms. Starlark
// transform files are relative to the package root and must be inside it.
func (t *tValue) transforms(v starlark.Value) ([]transform.Transform, error) {
	p, err := typed.ToPlain(v)
	if err != nil {
		return nil, fmt.Errorf("transforms: %v", err)
	}
	list, ok := p.([]any)
	if !ok {
		return nil, fmt.Errorf("transforms must be a list of dicts, got %s", v.Type())
	}
	for i, x := range list {
		m, _ := x.(map[string]any)
		s, _ := m["starlark"].(map[string]any)
		if f, ok := s["file"].(string); ok {
			if _, err := pkgsrc.Clean(f); err != nil {
				return nil, fmt.Errorf("transforms[%d]: starlark.file: %v", i, err)
			}
		}
	}
	return transform.Load(list, t.run.runner.opts.Dir)
}

func (t *tValue) eq(want bool) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var x, y starlark.Value
		msg := ""
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, "a", &x, "b", &y, "msg?", &msg); err != nil {
			return nil, err
		}
		eq, err := equal(x, y)
		if err != nil {
			return nil, err
		}
		if eq == want {
			return starlark.None, nil
		}
		var text string
		if want {
			text = fmt.Sprintf("t.eq: %s != %s", short(x), short(y))
			if d := structuralDiff(x, y); d != "" {
				text += "\n" + d
			}
		} else {
			text = fmt.Sprintf("t.ne: both values are %s", short(x))
		}
		return nil, &assertionError{withMsg(text, msg)}
	}
}

func (t *tValue) truth(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var x starlark.Value
	msg := ""
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "x", &x, "msg?", &msg); err != nil {
		return nil, err
	}
	if x.Truth() {
		return starlark.None, nil
	}
	return nil, &assertionError{withMsg(fmt.Sprintf("t.true: %s is not true", short(x)), msg)}
}

func (t *tValue) contains(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var container, item starlark.Value
	msg := ""
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "container", &container, "item", &item, "msg?", &msg); err != nil {
		return nil, err
	}
	var found bool
	switch c := container.(type) {
	case starlark.String:
		s, ok := item.(starlark.String)
		if !ok {
			return nil, fmt.Errorf("%s: 'in <string>' requires a string, got %s", b.Name(), item.Type())
		}
		found = strings.Contains(string(c), string(s))
	case starlark.Mapping:
		_, ok, err := c.Get(item)
		if err != nil {
			return nil, err
		}
		found = ok
	case starlark.Iterable:
		it := c.Iterate()
		defer it.Done()
		var x starlark.Value
		for it.Next(&x) {
			eq, err := equal(x, item)
			if err != nil {
				return nil, err
			}
			if eq {
				found = true
				break
			}
		}
	default:
		return nil, fmt.Errorf("%s: %s is not a container", b.Name(), container.Type())
	}
	if found {
		return starlark.None, nil
	}
	return nil, &assertionError{withMsg(fmt.Sprintf("t.contains: %s not found in %s", short(item), short(container)), msg)}
}

func (t *tValue) fails(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn starlark.Callable
	var substr string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &fn, &substr); err != nil {
		return nil, err
	}
	_, err := starlark.Call(thread, fn, nil, nil)
	if err == nil {
		return nil, &assertionError{fmt.Sprintf("t.fails: expected an error containing %q, but the call succeeded", substr)}
	}
	var ae *assertionError
	if errors.As(err, &ae) {
		return nil, err // an assertion inside fn failed: report it
	}
	msg := err.Error()
	if ee, ok := err.(*starlark.EvalError); ok && ee.Unwrap() != nil {
		msg = ee.Unwrap().Error()
	}
	if !strings.Contains(msg, substr) {
		return nil, &assertionError{fmt.Sprintf("t.fails: expected an error containing %q, got:\n%s", substr, indent(msg))}
	}
	return starlark.None, nil
}

func (t *tValue) snapshot(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	var v starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &name, &v); err != nil {
		return nil, err
	}
	if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
		return nil, fmt.Errorf("%s: invalid snapshot name %q", b.Name(), name)
	}
	content, err := snapshotText(v)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", b.Name(), err)
	}
	pos := ""
	if thread.CallStackDepth() > 1 {
		pos = thread.CallFrame(1).Pos.String()
	}
	if err := t.run.snaps.record(t.run, name, content, pos); err != nil {
		return nil, fmt.Errorf("%s: %v", b.Name(), err)
	}
	return starlark.None, nil
}

// snapshotText serializes a snapshot value: render results as canonical
// YAML without source comments (like values cases), anything else as
// canonical YAML.
func snapshotText(v starlark.Value) (string, error) {
	if r, ok := v.(*render.DepResult); ok {
		if r.Result != nil {
			return r.Result.YAML(render.OutputOptions{})
		}
		res := &render.Result{Phases: r.Phases()}
		return res.YAML(render.OutputOptions{})
	}
	p, err := typed.ToPlain(v)
	if err != nil {
		return "", err
	}
	return canon.YAML(p)
}

func (t *tValue) policy(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var res starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &res); err != nil {
		return nil, err
	}
	r, ok := res.(*render.DepResult)
	if !ok || r.Result == nil {
		return nil, fmt.Errorf("%s: want the result of t.render(), got %s", b.Name(), res.Type())
	}
	vs, _, err := r.Result.Policy(t.run.runner.opts.Base.Policy)
	if err != nil {
		return nil, err
	}
	objs := r.Result.Objects()
	out := make([]starlark.Value, len(vs))
	for i, v := range vs {
		out[i] = startype.NewResultValue(eval.PolicyViolationType, "violation", starlark.StringDict{
			"rule":    starlark.String(v.Rule),
			"level":   starlark.String(string(v.Level)),
			"object":  starlark.String(objs[v.Object].Ref()),
			"message": starlark.String(v.Message),
		})
	}
	return starlark.NewList(out), nil
}

func equal(x, y starlark.Value) (bool, error) {
	// Typed objects, values structs and dicts compare by content.
	px, errx := typed.ToPlain(x)
	py, erry := typed.ToPlain(y)
	if errx == nil && erry == nil && (isCompound(x) || isCompound(y)) {
		return typed.PlainEqual(px, py), nil
	}
	return starlark.Equal(x, y)
}

func isCompound(v starlark.Value) bool {
	switch v.(type) {
	case starlark.String, starlark.Bytes, starlark.Int, starlark.Float, starlark.Bool, starlark.NoneType:
		return false
	}
	return true
}

// structuralDiff lists the paths where two values differ.
func structuralDiff(x, y starlark.Value) string {
	px, err1 := typed.ToPlain(x)
	py, err2 := typed.ToPlain(y)
	if err1 != nil || err2 != nil || !isCompound(x) {
		return ""
	}
	var lines []string
	diffPlain(px, py, "", &lines)
	const limit = 20
	if len(lines) > limit {
		lines = append(lines[:limit], fmt.Sprintf("... and %d more", len(lines)-limit))
	}
	if len(lines) == 0 {
		return ""
	}
	return "  " + strings.Join(lines, "\n  ")
}

func diffPlain(a, b any, path string, out *[]string) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			av, ain := am[k]
			bv, bin := bm[k]
			p := path + "." + k
			switch {
			case !ain:
				*out = append(*out, fmt.Sprintf("%s: missing on the left, right has %s", p, plainShort(bv)))
			case !bin:
				*out = append(*out, fmt.Sprintf("%s: left has %s, missing on the right", p, plainShort(av)))
			default:
				diffPlain(av, bv, p, out)
			}
		}
		return
	}
	al, aok := a.([]any)
	bl, bok := b.([]any)
	if aok && bok && len(al) == len(bl) {
		for i := range al {
			diffPlain(al[i], bl[i], fmt.Sprintf("%s[%d]", path, i), out)
		}
		return
	}
	if !typed.PlainEqual(a, b) {
		if path == "" {
			path = "."
		}
		*out = append(*out, fmt.Sprintf("%s: %s != %s", path, plainShort(a), plainShort(b)))
	}
}

func plainShort(v any) string {
	b, err := json.Marshal(v) // sorted keys, one line
	if err != nil {
		return truncate(fmt.Sprint(v), 80)
	}
	return truncate(string(b), 80)
}

func short(v starlark.Value) string { return truncate(v.String(), 120) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func withMsg(text, msg string) string {
	if msg != "" {
		return msg + ": " + text
	}
	return text
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n    ")
}
