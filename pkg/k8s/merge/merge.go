package merge

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"sigs.k8s.io/structured-merge-diff/v6/schema"
	"sigs.k8s.io/structured-merge-diff/v6/typed"
)

// Apply merges patch into obj as server-side apply would merge an apply
// configuration with patch's fields into a live obj, and returns the
// result. obj and patch are not modified; the result shares no values
// with them. A nil schema means Deduced.
//
// Two extensions remove what a merge alone can't:
//
//   - a null value deletes the field (or map key);
//   - {"$patch": "delete"} as an element of a keyed list (list-type map)
//     deletes the element with the same keys; as an object's only
//     directive it deletes the object.
//
// and {"$patch": "replace"} replaces an object (as a key in it) or a list
// (as an element of it) instead of merging into it. Other strategic merge
// directives are errors. A patch object whose entries are all deletions
// changes nothing else, even when it is atomic.
func Apply(obj, patch map[string]any, s *Schema) (map[string]any, error) {
	if s == nil {
		s = Deduced
	}
	x := &extractor{s: s.pt.Schema}
	clean, drop, err := x.value(patch, s.pt.TypeRef, nil)
	if err != nil {
		return nil, err
	}
	if drop {
		clean = map[string]any{}
	}
	base := deepCopy(obj).(map[string]any)
	for _, p := range x.replace {
		remove(base, p)
	}
	lhs, err := s.pt.FromUnstructured(base, typed.AllowDuplicates)
	if err != nil {
		return nil, fmt.Errorf("object: %v", err)
	}
	rhs, err := s.pt.FromUnstructured(clean)
	if err != nil {
		return nil, fmt.Errorf("patch: %v", err)
	}
	merged, err := lhs.Merge(rhs)
	if err != nil {
		return nil, fmt.Errorf("merging: %v", err)
	}
	out, ok := deepCopy(merged.AsValue().Unstructured()).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("merging: the result isn't an object")
	}
	for _, p := range x.del {
		remove(out, p)
	}
	return out, nil
}

// step is one element of a path: a field (or map key), or the element of
// a keyed list with the given keys.
type step struct {
	field    string
	key      map[string]any // keyed list element
	defaults map[string]any // of the key fields, for elements without them
}

type path []step

func (p path) with(s step) path { return append(p[:len(p):len(p)], s) }

func (p path) String() string {
	var b strings.Builder
	for _, s := range p {
		if s.key == nil {
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.field)
			continue
		}
		ks := make([]string, 0, len(s.key))
		for k, v := range s.key {
			ks = append(ks, fmt.Sprintf("%s=%v", k, v))
		}
		sort.Strings(ks)
		b.WriteString("[" + strings.Join(ks, ",") + "]")
	}
	return b.String()
}

type extractor struct {
	s       *schema.Schema
	del     []path
	replace []path
}

const directive = "$patch"

func unsupported(k string) bool {
	return k == "$retainKeys" || strings.HasPrefix(k, "$setElementOrder/") || strings.HasPrefix(k, "$deleteFromPrimitiveList/")
}

// value returns the patch value without deletions and directives, which
// it records. drop reports a value that is only deletions.
func (x *extractor) value(v any, tr schema.TypeRef, p path) (any, bool, error) {
	atom, _ := x.s.Resolve(tr)
	switch v := v.(type) {
	case map[string]any:
		return x.object(v, atom, p)
	case []any:
		return x.list(v, atom, p)
	}
	return v, false, nil
}

func (x *extractor) object(m map[string]any, atom schema.Atom, p path) (any, bool, error) {
	if d, ok := m[directive]; ok {
		switch d {
		case "replace":
			x.replace = append(x.replace, p)
		case "delete":
			if len(m) != 1 {
				return nil, false, fmt.Errorf("%s: $patch: delete can't have other fields", where(p))
			}
			x.del = append(x.del, p)
			return nil, true, nil
		default:
			return nil, false, fmt.Errorf("%s: unknown $patch %v (want replace or delete)", where(p), d)
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, len(m))
	removed := 0
	for _, k := range keys {
		if k == directive {
			continue
		}
		if unsupported(k) {
			return nil, false, fmt.Errorf("%s: %s isn't supported (patches merge as server-side apply does); use a json patch", where(p), k)
		}
		cp := p.with(step{field: k})
		if m[k] == nil {
			x.del = append(x.del, cp)
			removed++
			continue
		}
		o, drop, err := x.value(m[k], fieldType(atom, k), cp)
		if err != nil {
			return nil, false, err
		}
		if drop {
			removed++
			continue
		}
		out[k] = o
	}
	if len(out) == 0 && removed > 0 && m[directive] == nil {
		return nil, true, nil
	}
	return out, false, nil
}

func (x *extractor) list(l []any, atom schema.Atom, p path) (any, bool, error) {
	lt := atom.List
	keyed := lt != nil && lt.ElementRelationship == schema.Associative && len(lt.Keys) > 0
	var defaults map[string]any
	if keyed {
		defaults = x.keyDefaults(lt)
	}
	out := make([]any, 0, len(l))
	removed := 0
	for _, e := range l {
		em, isMap := e.(map[string]any)
		if isMap {
			if d, ok := em[directive]; ok {
				switch d {
				case "replace":
					if len(em) != 1 {
						return nil, false, fmt.Errorf("%s: a $patch: replace element can't have other fields", where(p))
					}
					x.replace = append(x.replace, p)
					continue
				case "delete":
					if !keyed {
						return nil, false, fmt.Errorf("%s: $patch: delete needs a list with keys (x-kubernetes-list-type: map); this list is replaced as a whole", where(p))
					}
					k, err := keyOf(em, lt.Keys, defaults, p, true)
					if err != nil {
						return nil, false, err
					}
					x.del = append(x.del, p.with(step{key: k, defaults: defaults}))
					removed++
					continue
				default:
					return nil, false, fmt.Errorf("%s: unknown $patch %v (want replace or delete)", where(p), d)
				}
			}
		}
		if keyed && isMap {
			k, err := keyOf(em, lt.Keys, defaults, p, false)
			if err != nil {
				return nil, false, err
			}
			o, drop, err := x.value(em, lt.ElementType, p.with(step{key: k, defaults: defaults}))
			if err != nil {
				return nil, false, err
			}
			if drop {
				removed++
				continue
			}
			out = append(out, o)
			continue
		}
		out = append(out, e)
	}
	if len(out) == 0 && removed > 0 {
		return nil, true, nil
	}
	return out, false, nil
}

func (x *extractor) keyDefaults(lt *schema.List) map[string]any {
	d := map[string]any{}
	if a, ok := x.s.Resolve(lt.ElementType); ok && a.Map != nil {
		for _, f := range a.Map.Fields {
			if f.Default != nil {
				d[f.Name] = f.Default
			}
		}
	}
	return d
}

func keyOf(e map[string]any, keys []string, defaults map[string]any, p path, deleting bool) (map[string]any, error) {
	k := make(map[string]any, len(keys))
	for _, n := range keys {
		v, ok := e[n]
		if !ok {
			v, ok = defaults[n]
		}
		if !ok {
			what := "an element"
			if deleting {
				what = "a $patch: delete element"
			}
			return nil, fmt.Errorf("%s: %s needs the list's key %q (keys: %s)", where(p), what, n, strings.Join(keys, ", "))
		}
		k[n] = v
	}
	return k, nil
}

func fieldType(atom schema.Atom, name string) schema.TypeRef {
	if atom.Map == nil {
		return named(deducedName)
	}
	for _, f := range atom.Map.Fields {
		if f.Name == name {
			return f.Type
		}
	}
	if atom.Map.ElementType == (schema.TypeRef{}) {
		return named(deducedName)
	}
	return atom.Map.ElementType
}

func where(p path) string {
	if len(p) == 0 {
		return "patch"
	}
	return p.String()
}

// remove deletes the value at p from root, if it exists. A keyed step
// deletes every element with those keys (objects may have duplicates).
func remove(root map[string]any, p path) {
	var owner map[string]any // the object holding the current list
	var field string
	var cur any = root
	for i, s := range p {
		last := i == len(p)-1
		if s.key == nil {
			m, ok := cur.(map[string]any)
			if !ok {
				return
			}
			if last {
				delete(m, s.field)
				return
			}
			owner, field, cur = m, s.field, m[s.field]
			continue
		}
		l, ok := cur.([]any)
		if !ok || owner == nil {
			return
		}
		if last {
			kept := l[:0:0]
			for _, e := range l {
				if !matches(e, s) {
					kept = append(kept, e)
				}
			}
			owner[field] = kept
			return
		}
		cur, owner = nil, nil
		for _, e := range l {
			if matches(e, s) {
				cur = e
				break
			}
		}
	}
}

func deepCopy(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

func matches(e any, s step) bool {
	m, ok := e.(map[string]any)
	if !ok {
		return false
	}
	for k, want := range s.key {
		got, ok := m[k]
		if !ok {
			got, ok = s.defaults[k]
		}
		if !ok || !scalarEqual(got, want) {
			return false
		}
	}
	return true
}

func scalarEqual(a, b any) bool {
	if fa, ok := number(a); ok {
		fb, ok := number(b)
		return ok && fa == fb
	}
	return reflect.DeepEqual(a, b)
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	}
	return 0, false
}
