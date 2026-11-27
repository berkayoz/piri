package typed

import (
	"fmt"
	"math"
	"piri.dev/piri/pkg/k8s/quantity"
	"sort"

	"piri.dev/piri/pkg/k8s/types"
)

// Validator checks plain Go value trees against the type bundle. It is used
// for the final object check during Normalize (catching in-place list/dict
// mutations and untyped dict objects) and for s.k8s() values schemas.
type Validator struct {
	Bundle *types.Bundle
	// CheckRequired enables required-field checks.
	CheckRequired bool
}

// ValidateObject validates v against def and returns all problems found.
func (vd *Validator) ValidateObject(def *types.TypeDef, v any, path string) []error {
	var errs []error
	vd.object(def, v, path, &errs)
	return errs
}

// ValidateField validates v against a field schema.
func (vd *Validator) ValidateField(f *types.Field, v any, path string) []error {
	var errs []error
	vd.field(f, v, path, &errs)
	return errs
}

func (vd *Validator) object(def *types.TypeDef, v any, path string, errs *[]error) {
	m, ok := v.(map[string]any)
	if !ok {
		*errs = append(*errs, fmt.Errorf("%s: want object, got %s", path, plainType(v)))
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f, ok := def.Fields[k]
		if !ok {
			if !def.Open {
				names := make([]string, 0, len(def.Fields))
				for n := range def.Fields {
					names = append(names, n)
				}
				*errs = append(*errs, fmt.Errorf("%s: unknown field %q%s", path, k, hint(k, names)))
			}
			continue
		}
		vd.field(f, m[k], path+"."+k, errs)
	}
	if vd.CheckRequired {
		for _, r := range def.Required {
			if _, ok := m[r]; !ok {
				*errs = append(*errs, fmt.Errorf("%s: missing required field %q", path, r))
			}
		}
	}
}

func (vd *Validator) field(f *types.Field, v any, path string, errs *[]error) {
	if v == nil {
		return
	}
	bad := func(want string) {
		*errs = append(*errs, fmt.Errorf("%s: want %s, got %s", path, want, plainType(v)))
	}
	switch f.Kind {
	case types.KindAny:
	case types.KindObject:
		if def := vd.Bundle.Type(f); def != nil {
			vd.object(def, v, path, errs)
		}
	case types.KindArray:
		xs, ok := v.([]any)
		if !ok {
			bad("list")
			return
		}
		for i, x := range xs {
			vd.field(f.Items, x, fmt.Sprintf("%s[%d]", path, i), errs)
		}
	case types.KindMap:
		m, ok := v.(map[string]any)
		if !ok {
			bad("map")
			return
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			vd.field(f.Items, m[k], fmt.Sprintf("%s[%q]", path, k), errs)
		}
	case types.KindString:
		s, ok := v.(string)
		if !ok {
			bad("string")
			return
		}
		if err := checkEnum(f, s, path); err != nil {
			*errs = append(*errs, err)
		}
	case types.KindInteger:
		n, ok := v.(int64)
		if !ok {
			bad("int")
			return
		}
		if f.Format == "int32" && (n < math.MinInt32 || n > math.MaxInt32) {
			*errs = append(*errs, fmt.Errorf("%s: integer %d out of int32 range", path, n))
		}
	case types.KindNumber:
		switch v.(type) {
		case int64, float64:
		default:
			bad("number")
		}
	case types.KindBoolean:
		if _, ok := v.(bool); !ok {
			bad("bool")
		}
	case types.KindIntOrString:
		switch v.(type) {
		case int64, string:
		default:
			bad("int or string")
		}
	case types.KindQuantity:
		switch x := v.(type) {
		case int64, float64:
		case string:
			if _, err := quantity.Parse(x); err != nil {
				*errs = append(*errs, fmt.Errorf("%s: %v", path, err))
			}
		default:
			bad("quantity")
		}
	}
}

func plainType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case int64:
		return "int"
	case float64:
		return "float"
	case bool:
		return "bool"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	}
	return fmt.Sprintf("%T", v)
}
