package render

import (
	"fmt"
	"reflect"
	"sort"

	"piri.dev/piri/pkg/diag"
)

// OrderDependence compares a normal render with one made with
// Request.ReverseMapOrder and reports every object whose content changed:
// such output depends on the iteration order of a ctx.values map
// (docs/04-starlark-runtime.md#determinism-guarantees).
func OrderDependence(normal, reversed *Result) []*diag.Diagnostic {
	rev := map[string]*Object{}
	for _, o := range reversed.Objects() {
		rev[o.Ref()] = o
	}
	var out []*diag.Diagnostic
	for _, o := range normal.Objects() {
		r, ok := rev[o.Ref()]
		if !ok {
			out = append(out, orderDiag(o, "", "the object is only rendered for one map order"))
			continue
		}
		if p, differs := firstDiff(o.Data, r.Data, ""); differs {
			out = append(out, orderDiag(o, p, ""))
		}
		delete(rev, o.Ref())
	}
	var extra []string
	for ref := range rev {
		extra = append(extra, ref)
	}
	sort.Strings(extra)
	for _, ref := range extra {
		out = append(out, orderDiag(rev[ref], "", "the object is only rendered for one map order"))
	}
	return out
}

func orderDiag(o *Object, path, detail string) *diag.Diagnostic {
	msg := o.Ref()
	if path != "" {
		msg += path
	}
	msg += ": output depends on the iteration order of a values map"
	if detail != "" {
		msg += " (" + detail + ")"
	}
	d := diag.New("lint", msg)
	d.Severity = diag.Warning
	d.Hint = "iterate over sorted(...) when the order affects output, or use s.list in the schema"
	if o.Source != "" {
		d.Origin = o.Source
	}
	return d
}

// firstDiff returns the path of the first difference between two plain trees.
func firstDiff(a, b any, path string) (string, bool) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return path, true
		}
		keys := make([]string, 0, len(x)+len(y))
		for k := range x {
			keys = append(keys, k)
		}
		for k := range y {
			if _, dup := x[k]; !dup {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p, d := firstDiff(x[k], y[k], path+"."+k); d {
				return p, true
			}
		}
		return "", false
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return path, true
		}
		for i := range x {
			if p, d := firstDiff(x[i], y[i], fmt.Sprintf("%s[%d]", path, i)); d {
				return p, true
			}
		}
		return "", false
	}
	return path, !reflect.DeepEqual(a, b)
}
