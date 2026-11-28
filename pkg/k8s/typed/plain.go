package typed

import (
	"fmt"
	"math"
	"reflect"
	"sort"

	"go.starlark.net/starlark"

	"piri.dev/piri/pkg/k8s/quantity"
)

// ToPlain converts a Starlark value tree into plain Go values:
// map[string]any, []any, string, int64, float64, bool, nil.
// Dict entries whose value is None are dropped.
func ToPlain(v starlark.Value) (any, error) { return toPlain(v, "", false) }

// ToPlainValues is ToPlain for values layers: dict entries whose value is
// None are kept as nil, the null marker that unsets a value (as in YAML).
func ToPlainValues(v starlark.Value) (any, error) { return toPlain(v, "", true) }

func toPlain(v starlark.Value, path string, keepNone bool) (any, error) {
	switch x := v.(type) {
	case starlark.NoneType:
		return nil, nil
	case starlark.Bool:
		return bool(x), nil
	case starlark.Int:
		n, ok := x.Int64()
		if !ok {
			return nil, fmt.Errorf("%s: integer %s too large", pathOr(path), x)
		}
		return n, nil
	case starlark.Float:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%s: %v cannot be serialized", pathOr(path), f)
		}
		return f, nil
	case starlark.String:
		return string(x), nil
	case quantity.Value:
		return x.String(), nil
	case starlark.Bytes:
		return nil, fmt.Errorf("%s: bytes cannot be serialized; use base64.encode()", pathOr(path))
	}
	if items, ok := mappingItems(v); ok {
		m := make(map[string]any, len(items))
		for _, kv := range items {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("%s: dict keys must be strings, got %s", pathOr(path), kv[0].Type())
			}
			if kv[1] == starlark.None {
				if keepNone {
					m[string(k)] = nil
				}
				continue
			}
			pv, err := toPlain(kv[1], path+"."+string(k), keepNone)
			if err != nil {
				return nil, err
			}
			m[string(k)] = pv
		}
		return m, nil
	}
	if elems, ok := seqElems(v); ok {
		out := make([]any, len(elems))
		for i, e := range elems {
			if e == starlark.None {
				return nil, fmt.Errorf("%s[%d]: None is not allowed in lists", path, i)
			}
			pe, err := toPlain(e, fmt.Sprintf("%s[%d]", path, i), keepNone)
			if err != nil {
				return nil, err
			}
			out[i] = pe
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: value of type %s cannot be serialized", pathOr(path), v.Type())
}

func pathOr(p string) string {
	if p == "" {
		return "value"
	}
	return p
}

// FromPlain converts plain Go values into Starlark values.
// Maps become dicts with sorted keys.
func FromPlain(v any) (starlark.Value, error) {
	switch x := v.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(x), nil
	case int:
		return starlark.MakeInt(x), nil
	case int64:
		return starlark.MakeInt64(x), nil
	case uint64:
		return starlark.MakeUint64(x), nil
	case float64:
		return starlark.Float(x), nil
	case string:
		return starlark.String(x), nil
	case []any:
		elems := make([]starlark.Value, len(x))
		for i, e := range x {
			se, err := FromPlain(e)
			if err != nil {
				return nil, err
			}
			elems[i] = se
		}
		return starlark.NewList(elems), nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		d := starlark.NewDict(len(x))
		for _, k := range keys {
			sv, err := FromPlain(x[k])
			if err != nil {
				return nil, err
			}
			_ = d.SetKey(starlark.String(k), sv)
		}
		return d, nil
	}
	return nil, fmt.Errorf("cannot convert %T to Starlark", v)
}

// ToStarlarkDict returns a deep, unfrozen plain-dict copy of v.
func ToStarlarkDict(v starlark.Value) (starlark.Value, error) {
	p, err := ToPlain(v)
	if err != nil {
		return nil, err
	}
	return FromPlain(p)
}

// PlainEqual compares two plain values, treating int64 and float64 with equal
// numeric value as equal.
func PlainEqual(a, b any) bool {
	switch x := a.(type) {
	case int64:
		switch y := b.(type) {
		case int64:
			return x == y
		case float64:
			return float64(x) == y
		}
		return false
	case float64:
		switch y := b.(type) {
		case float64:
			return x == y
		case int64:
			return x == float64(y)
		}
		return false
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !PlainEqual(xv, yv) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !PlainEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}
