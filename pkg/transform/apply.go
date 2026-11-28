package transform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"strings"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
)

// Object is the view of a rendered object transforms work on.
type Object struct {
	Data map[string]any
	// Phase is the object's phase.
	Phase string
	// Source is the alias of the dependency that rendered the object, ""
	// for the root package.
	Source string
	// Orig is the caller's object this one came from (nil for objects a
	// Starlark transform created). Apply keeps it on patched objects.
	Orig any
}

// Env is what Apply needs from the renderer.
type Env struct {
	// Namespace returns the namespace an object will have after Normalize
	// (the release namespace for namespaced kinds without one), so that
	// target namespaces match what `piri render` prints.
	Namespace func(o *Object) string
	// Starlark runs a Starlark transform (index i) on the objects and
	// returns the new list.
	Starlark func(i int, t *Starlark, objs []*Object) ([]*Object, error)
	// PatchMeta returns the strategic merge metadata of a kind, from the
	// target Kubernetes minor's types or a CRD's schema; nil for kinds
	// whose type isn't known, which get a JSON merge patch.
	PatchMeta func(apiVersion, kind string) strategicpatch.LookupPatchMeta
}

// Error is a transform failure, naming the transform.
type Error struct {
	Index int
	What  string
	Err   error
}

func (e *Error) Error() string {
	return fmt.Sprintf("transforms[%d] (%s): %v", e.Index, e.What, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Apply runs the transforms in order and returns the new object list.
func Apply(ts []Transform, objs []*Object, env Env) ([]*Object, error) {
	for i := range ts {
		t := &ts[i]
		fail := func(err error) error { return &Error{Index: i, What: t.Describe(), Err: err} }
		var err error
		switch {
		case t.Starlark != nil:
			if env.Starlark == nil {
				return nil, fail(fmt.Errorf("starlark transforms are not available here"))
			}
			objs, err = env.Starlark(i, t.Starlark, objs)
			if err != nil {
				return nil, err
			}
			continue
		case t.Drop != nil:
			sel, err := t.Drop.Target.compile()
			if err != nil {
				return nil, fail(err)
			}
			kept := objs[:0:0]
			n := 0
			for _, o := range objs {
				if sel.match(o, env) {
					n++
					continue
				}
				kept = append(kept, o)
			}
			if n == 0 && !t.Optional {
				return nil, fail(noMatch(&t.Drop.Target))
			}
			objs = kept
		case t.Patch != nil:
			sel, err := t.Patch.Target.compile()
			if err != nil {
				return nil, fail(err)
			}
			n := 0
			for _, o := range objs {
				if !sel.match(o, env) {
					continue
				}
				n++
				var data map[string]any
				if t.Patch.Merge != nil {
					data, err = strategicMerge(o.Data, t.Patch.Merge, env.patchMeta(o.Data))
				} else {
					data, err = applyJSONPatch(o.Data, t.Patch.JSON)
				}
				if err != nil {
					return nil, fail(fmt.Errorf("%s: %v", ref(o.Data), err))
				}
				o.Data = data
			}
			if n == 0 && !t.Optional {
				return nil, fail(noMatch(&t.Patch.Target))
			}
		default:
			var target Target
			if t.Target != nil {
				target = *t.Target
			}
			sel, err := target.compile()
			if err != nil {
				return nil, fail(err)
			}
			n := 0
			for _, o := range objs {
				if !sel.match(o, env) {
					continue
				}
				n++
				setMeta(o.Data, "labels", t.Labels)
				setMeta(o.Data, "annotations", t.Annotations)
			}
			if n == 0 && !t.Optional && !target.IsEmpty() {
				return nil, fail(noMatch(&target))
			}
		}
	}
	return objs, nil
}

func noMatch(t *Target) error {
	return fmt.Errorf("target %s matches no objects; the package may have changed (set optional: true to allow this)", t)
}

func setMeta(data map[string]any, field string, kv map[string]string) {
	if len(kv) == 0 {
		return
	}
	md, _ := data["metadata"].(map[string]any)
	if md == nil {
		md = map[string]any{}
		data["metadata"] = md
	}
	m, _ := md[field].(map[string]any)
	if m == nil {
		m = map[string]any{}
		md[field] = m
	}
	for k, v := range kv {
		m[k] = v
	}
}

type selector struct {
	t      Target
	labels labels.Selector
}

func (t *Target) compile() (*selector, error) {
	s := &selector{t: *t}
	if t.LabelSelector != "" {
		ls, err := labels.Parse(t.LabelSelector)
		if err != nil {
			return nil, fmt.Errorf("labelSelector: %v", err)
		}
		s.labels = ls
	}
	return s, nil
}

func glob(pattern, s string) bool {
	if pattern == "" {
		return true
	}
	ok, _ := path.Match(pattern, s)
	return ok
}

func (s *selector) match(o *Object, env Env) bool {
	t := &s.t
	group, version := splitAPIVersion(str(o.Data, "apiVersion"))
	if t.Group != "" && t.Group != group {
		return false
	}
	if t.Version != "" && t.Version != version {
		return false
	}
	md, _ := o.Data["metadata"].(map[string]any)
	if !glob(t.Kind, str(o.Data, "kind")) || !glob(t.Name, str(md, "name")) {
		return false
	}
	if t.Namespace != "" {
		ns := str(md, "namespace")
		if env.Namespace != nil {
			ns = env.Namespace(o)
		}
		if !glob(t.Namespace, ns) {
			return false
		}
	}
	if t.Phase != "" && t.Phase != o.Phase {
		return false
	}
	if t.Source != "" {
		src := o.Source
		if src == "" {
			src = "self"
		}
		if t.Source != src {
			return false
		}
	}
	if s.labels != nil {
		set := labels.Set{}
		lm, _ := md["labels"].(map[string]any)
		for k, v := range lm {
			if sv, ok := v.(string); ok {
				set[k] = sv
			}
		}
		if !s.labels.Matches(set) {
			return false
		}
	}
	return true
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func splitAPIVersion(av string) (group, version string) {
	if i := strings.Index(av, "/"); i >= 0 {
		return av[:i], av[i+1:]
	}
	return "", av
}

func ref(data map[string]any) string {
	md, _ := data["metadata"].(map[string]any)
	group, _ := splitAPIVersion(str(data, "apiVersion"))
	gk := str(data, "kind")
	if group != "" {
		gk = group + "/" + gk
	}
	ns := str(md, "namespace")
	if ns != "" {
		ns += "/"
	}
	return gk + " " + ns + str(md, "name")
}

func (env Env) patchMeta(data map[string]any) strategicpatch.LookupPatchMeta {
	if env.PatchMeta == nil {
		return nil
	}
	return env.PatchMeta(str(data, "apiVersion"), str(data, "kind"))
}

// strategicMerge applies a strategic merge patch with the kind's patch
// metadata (as kubectl patch does for built-in kinds). Kinds without
// known types get an RFC 7386 JSON merge patch, where lists are replaced.
func strategicMerge(data, patch map[string]any, meta strategicpatch.LookupPatchMeta) (map[string]any, error) {
	orig, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	p, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	var out []byte
	if meta != nil {
		out, err = strategicpatch.StrategicMergePatchUsingLookupPatchMeta(orig, p, meta)
		if err != nil {
			return nil, err
		}
	} else {
		out, err = jsonpatch.MergePatch(orig, p)
		if err != nil {
			return nil, err
		}
	}
	return decodeObject(out)
}

func jsonPatch(ops []any) (jsonpatch.Patch, error) {
	b, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	p, err := jsonpatch.DecodePatch(b)
	if err != nil {
		return nil, err
	}
	for i, op := range p {
		kind := op.Kind()
		switch kind {
		case "add", "remove", "replace", "move", "copy", "test":
		default:
			return nil, fmt.Errorf("[%d]: unknown op %q", i, kind)
		}
		if _, err := op.Path(); err != nil {
			return nil, fmt.Errorf("[%d]: %v", i, err)
		}
	}
	return p, nil
}

func applyJSONPatch(data map[string]any, ops []any) (map[string]any, error) {
	p, err := jsonPatch(ops)
	if err != nil {
		return nil, err
	}
	orig, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	out, err := p.Apply(orig)
	if err != nil {
		return nil, err
	}
	return decodeObject(out)
}

func decodeObject(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	m, ok := fromJSONNumbers(v).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the patch turned the object into %T", v)
	}
	return m, nil
}

// fromJSONNumbers converts json.Number to the int64/float64 of render
// data. A number without a fraction or exponent is an int64.
func fromJSONNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		s := x.String()
		if !strings.ContainsAny(s, ".eE") {
			if i, err := x.Int64(); err == nil {
				return i
			}
		}
		f, err := x.Float64()
		if err != nil || math.IsInf(f, 0) {
			return s
		}
		return f
	case map[string]any:
		for k, e := range x {
			x[k] = fromJSONNumbers(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = fromJSONNumbers(e)
		}
		return x
	}
	return v
}
