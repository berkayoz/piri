// Package schema implements piri's values schema: the s.* DSL used in
// schema.star, validation with provenance, default filling, and the frozen
// ctx.values struct handed to package code.
package schema

import (
	"fmt"
	"piri.dev/piri/pkg/k8s/quantity"
	"regexp"
	"sort"
	"strings"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/values"
)

// Kinds of schema nodes.
const (
	String = "string"
	Int    = "int"
	Number = "number"
	Bool   = "bool"
	Enum   = "enum"
	List   = "list"
	Map    = "map"
	Object = "object"
	OneOf  = "one_of"
	Any    = "any"
	K8s    = "k8s"
)

// Schema is one node of a values schema.
type Schema struct {
	Kind       string
	Doc        string
	Deprecated string
	Default    any
	HasDefault bool
	// DefaultOrder is the key order of maps inside Default, keyed by path
	// relative to the default ("" is the default itself).
	DefaultOrder map[string][]string
	Optional     bool
	Sensitive    bool
	Examples     []any

	// string
	MinLen, MaxLen *int
	Pattern        *regexp.Regexp
	Format         string
	// int / number
	Min, Max *float64
	// enum
	EnumValues []any
	// list / map
	Items              *Schema
	MinItems, MaxItems *int
	Unique             bool
	// object
	Fields     map[string]*Schema
	FieldOrder []string
	Additional bool
	// one_of
	Alternatives []*Schema
	// json is set on the root of a schema read from values.schema.json.
	json *jsonInfo
	// DepAlias is set on the root object of a dependency's schema
	// embedded with s.dep(alias).
	DepAlias string
	// k8s (s.k8s and s.crd)
	K8sType   string // "core/v1.ResourceRequirements"
	K8sField  *types.Field
	k8sBundle *types.Bundle
	// typ is the static type of the values of this node (startypes.go).
	typ *typeCell
}

// Problem is a values validation finding.
type Problem struct {
	Path    string
	Message string
	Source  values.Source
	HasSrc  bool
	Warning bool
}

func (p Problem) Error() string {
	s := fmt.Sprintf("%s: %s", values.DisplayPath(p.Path), p.Message)
	if p.HasSrc {
		s += fmt.Sprintf(" (from %s)", p.Source)
	}
	return s
}

// Result is the outcome of applying a schema to values.
type Result struct {
	Data     map[string]any
	Errors   []Problem
	Warnings []Problem
	// Sensitive lists paths of values marked sensitive that were set.
	Sensitive []string
	// SensitiveValues are the string values under those paths, so the
	// renderer can warn when one flows into a ConfigMap or annotation.
	SensitiveValues []SensitiveValue
	// Order is the source key order of every map in Data (see values.Values.Order).
	Order map[string][]string
}

// Apply validates merged values against the schema, fills defaults and
// returns the final tree. All problems are collected, not just the first.
func Apply(root *Schema, v *values.Values) *Result {
	a := &applier{vals: v, res: &Result{Order: map[string][]string{}}}
	values.CopyOrder(a.res.Order, v.Order, "", "")
	out := a.walk(root, v.Data, true, "")
	if m, ok := out.(map[string]any); ok {
		a.res.Data = m
	} else {
		a.res.Data = map[string]any{}
	}
	return a.res
}

type applier struct {
	vals *values.Values
	res  *Result
}

func (a *applier) problem(path, format string, args ...any) {
	p := Problem{Path: path, Message: fmt.Sprintf(format, args...)}
	p.Source, p.HasSrc = a.vals.SourceOf(path)
	a.res.Errors = append(a.res.Errors, p)
}

func (a *applier) warn(path, format string, args ...any) {
	p := Problem{Path: path, Message: fmt.Sprintf(format, args...), Warning: true}
	p.Source, p.HasSrc = a.vals.SourceOf(path)
	a.res.Warnings = append(a.res.Warnings, p)
}

func (a *applier) walk(s *Schema, v any, present bool, path string) any {
	if s.json == nil || s.json.validator == nil {
		return a.walkNode(s, v, present, path)
	}
	// values.schema.json: keywords the conversion doesn't model are checked
	// on the defaulted value by the full validator.
	n := len(a.res.Errors)
	out := a.walkNode(s, v, present, path)
	if out != nil {
		a.validateJSON(s.json, out, path, a.res.Errors[n:])
	}
	return out
}

func (a *applier) walkNode(s *Schema, v any, present bool, path string) any {
	if !present || v == nil {
		switch {
		case s.HasDefault:
			values.CopyOrder(a.res.Order, s.DefaultOrder, "", path)
			if s.Sensitive {
				a.collectSensitive(s.Default, path)
			}
			return values.DeepCopy(s.Default)
		case s.Kind == Object && !s.Optional:
			return a.walk(s, map[string]any{}, true, path)
		case s.Optional, s.Kind == Any:
			return nil
		default:
			a.problem(path, "required value is missing")
			return nil
		}
	}
	if s.Deprecated != "" {
		a.warn(path, "deprecated: %s", s.Deprecated)
	}
	if s.Sensitive {
		a.res.Sensitive = append(a.res.Sensitive, path)
		a.collectSensitive(v, path)
	}
	switch s.Kind {
	case Any:
		return values.StripNulls(v)
	case K8s:
		if m, ok := v.(map[string]any); ok {
			v = a.mergeDefault(s, m, path)
		}
		v = values.StripNulls(v)
		vd := &typed.Validator{Bundle: s.k8sBundle}
		for _, err := range vd.ValidateField(s.K8sField, v, path) {
			msg := err.Error()
			// The validator prefixes its own path; re-anchor it for provenance.
			p := path
			if i := strings.Index(msg, ": "); i >= 0 {
				p, msg = msg[:i], msg[i+2:]
			}
			a.problem(p, "%s (%s)", msg, s.K8sType)
		}
		return v
	case String:
		str, ok := v.(string)
		if !ok {
			a.problem(path, "want string, got %s", typeName(v))
			return v
		}
		a.checkString(s, str, path)
		return v
	case Int:
		n, ok := v.(int64)
		if !ok {
			a.problem(path, "want int, got %s", typeName(v))
			return v
		}
		a.checkRange(s, float64(n), path)
		return v
	case Number:
		var f float64
		switch x := v.(type) {
		case int64:
			f = float64(x)
		case float64:
			f = x
		default:
			a.problem(path, "want number, got %s", typeName(v))
			return v
		}
		a.checkRange(s, f, path)
		return v
	case Bool:
		if _, ok := v.(bool); !ok {
			a.problem(path, "want bool, got %s", typeName(v))
		}
		return v
	case Enum:
		for _, e := range s.EnumValues {
			if typed.PlainEqual(e, v) {
				return v
			}
		}
		a.problem(path, "%s is not one of %s", repr(v), reprList(s.EnumValues))
		return v
	case List:
		xs, ok := v.([]any)
		if !ok {
			a.problem(path, "want list, got %s", typeName(v))
			return v
		}
		if s.MinItems != nil && len(xs) < *s.MinItems {
			a.problem(path, "must have at least %d items, has %d", *s.MinItems, len(xs))
		}
		if s.MaxItems != nil && len(xs) > *s.MaxItems {
			a.problem(path, "must have at most %d items, has %d", *s.MaxItems, len(xs))
		}
		out := make([]any, len(xs))
		for i, x := range xs {
			ip := values.Index(path, i)
			if x == nil {
				a.problem(ip, "null is not allowed in lists")
				continue
			}
			out[i] = a.walk(s.Items, x, true, ip)
		}
		if s.Unique {
			for i := range out {
				for j := 0; j < i; j++ {
					if typed.PlainEqual(out[i], out[j]) {
						a.problem(values.Index(path, i), "duplicate of item %d", j)
					}
				}
			}
		}
		return out
	case Map:
		m, ok := v.(map[string]any)
		if !ok {
			a.problem(path, "want map, got %s", typeName(v))
			return v
		}
		m = a.mergeDefault(s, m, path)
		out := make(map[string]any, len(m))
		for _, k := range sortedKeys(m) {
			if m[k] == nil {
				continue
			}
			out[k] = a.walk(s.Items, m[k], true, values.Key(path, k))
		}
		return out
	case Object:
		m, ok := v.(map[string]any)
		if !ok {
			a.problem(path, "want object, got %s", typeName(v))
			return v
		}
		m = a.mergeDefault(s, m, path)
		out := map[string]any{}
		for _, k := range sortedKeys(m) {
			if _, known := s.Fields[k]; known || m[k] == nil {
				continue // a null for an unknown key unsets nothing
			}
			if s.Additional {
				if m[k] != nil {
					out[k] = values.StripNulls(m[k])
				}
				continue
			}
			a.problem(values.Key(path, k), "unknown key%s", typed.Hint(k, s.FieldOrder))
		}
		for _, k := range s.FieldOrder {
			fv, present := m[k]
			r := a.walk(s.Fields[k], fv, present, values.Key(path, k))
			if r != nil {
				out[k] = r
			}
		}
		return out
	case OneOf:
		for _, alt := range s.Alternatives {
			trial := &applier{vals: a.vals, res: &Result{}}
			r := trial.walk(alt, v, true, path)
			if len(trial.res.Errors) == 0 {
				a.res.Warnings = append(a.res.Warnings, trial.res.Warnings...)
				return r
			}
		}
		a.problem(path, "value matches none of the allowed alternatives")
		return v
	}
	return v
}

var formats = map[string]*regexp.Regexp{
	"hostname":  regexp.MustCompile(`^(\*\.)?[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`),
	"dns-label": regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`),
	"email":     regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`),
	"uri":       regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://\S+$`),
	"duration":  regexp.MustCompile(`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`),
	"quantity":  nil, // checked with the quantity parser
	"image":     regexp.MustCompile(`^[a-z0-9]+([._/:-][a-zA-Z0-9]+)*(@sha256:[a-f0-9]{64})?$`),
}

func knownFormat(f string) bool { _, ok := formats[f]; return ok }

// Formats lists the supported string formats.
func Formats() []string {
	out := make([]string, 0, len(formats))
	for k := range formats {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (a *applier) checkString(s *Schema, str, path string) {
	n := len([]rune(str))
	if s.MinLen != nil && n < *s.MinLen {
		a.problem(path, "must be at least %d characters", *s.MinLen)
	}
	if s.MaxLen != nil && n > *s.MaxLen {
		a.problem(path, "must be at most %d characters", *s.MaxLen)
	}
	if s.Pattern != nil && !s.Pattern.MatchString(str) {
		a.problem(path, "%q does not match pattern %s", str, s.Pattern)
	}
	if s.Format != "" {
		if s.Format == "quantity" {
			if _, err := quantity.Parse(str); err != nil {
				a.problem(path, "%q is not a valid quantity", str)
			}
		} else if re := formats[s.Format]; re != nil && !re.MatchString(str) {
			a.problem(path, "%q is not a valid %s", str, s.Format)
		}
	}
}

func (a *applier) checkRange(s *Schema, f float64, path string) {
	if s.Min != nil && f < *s.Min {
		a.problem(path, "must be >= %v, got %v", *s.Min, f)
	}
	if s.Max != nil && f > *s.Max {
		a.problem(path, "must be <= %v, got %v", *s.Max, f)
	}
}

func typeName(v any) string {
	switch v.(type) {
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
		return "map"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

func repr(v any) string {
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprint(v)
}

func reprList(vs []any) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = repr(v)
	}
	return strings.Join(parts, ", ")
}

// AnyPaths lists the paths of s.any() fields (lint warns about them).
func AnyPaths(s *Schema) []string {
	var out []string
	var walk func(*Schema, string)
	walk = func(s *Schema, path string) {
		if s == nil {
			return
		}
		switch s.Kind {
		case Any:
			out = append(out, values.DisplayPath(path))
		case Object:
			for _, k := range s.FieldOrder {
				walk(s.Fields[k], values.Key(path, k))
			}
		case List:
			walk(s.Items, path+"[]")
		case Map:
			walk(s.Items, path+"[*]")
		case OneOf:
			for _, a := range s.Alternatives {
				walk(a, path)
			}
		}
	}
	walk(s, "")
	return out
}

// SensitiveValue is a set value marked sensitive = True.
type SensitiveValue struct {
	Path  string
	Value string
}

func (a *applier) collectSensitive(v any, path string) {
	switch x := v.(type) {
	case string:
		a.res.SensitiveValues = append(a.res.SensitiveValues, SensitiveValue{Path: path, Value: x})
	case map[string]any:
		for _, k := range sortedKeys(x) {
			a.collectSensitive(x[k], values.Key(path, k))
		}
	case []any:
		for i, e := range x {
			a.collectSensitive(e, values.Index(path, i))
		}
	}
}

// mergeUnder returns over merged onto a copy of base: maps merge
// recursively, everything else in over replaces.
// mergeDefault merges a set map over the schema's map default: defaults are
// the lowest values layer and maps merge recursively (docs/05), so setting
// resources.requests.cpu keeps the default limits.
func (a *applier) mergeDefault(s *Schema, m map[string]any, path string) map[string]any {
	if !s.HasDefault {
		return m
	}
	dm, ok := s.Default.(map[string]any)
	if !ok {
		return m
	}
	for p, ks := range s.DefaultOrder {
		have := a.res.Order[path+p]
		merged := append([]string(nil), ks...)
		for _, k := range have {
			if !contains(merged, k) {
				merged = append(merged, k)
			}
		}
		a.res.Order[path+p] = merged
	}
	return mergeUnder(dm, m)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// mergeUnder returns over merged onto a copy of base. A nil in over (a
// null marker) deletes the key from base.
func mergeUnder(base, over map[string]any) map[string]any {
	out := values.DeepCopy(base).(map[string]any)
	for k, v := range over {
		if v == nil {
			delete(out, k)
			continue
		}
		if om, ok := v.(map[string]any); ok {
			if bm, ok := out[k].(map[string]any); ok {
				out[k] = mergeUnder(bm, om)
				continue
			}
		}
		out[k] = values.StripNulls(v)
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Open returns the schema used when a package declares none: any values allowed.
func Open() *Schema { return &Schema{Kind: Object, Additional: true, Fields: map[string]*Schema{}} }
