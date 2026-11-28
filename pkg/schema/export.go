package schema

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/render/canon"
)

// Draft is the JSON Schema dialect piri exports (docs/05 "JSON Schema export").
const Draft = "https://json-schema.org/draft/2020-12/schema"

// Extension keywords in exported schemas. JSON Schema ignores unknown
// keywords, so editors and registries can use the standard part while piri
// keeps the information it needs to read an exported schema back.
const (
	// KeyFormat holds a piri string format that has no JSON Schema
	// equivalent (the value is also checked by an equivalent "pattern").
	KeyFormat = "x-piri-format"
	// KeyDeprecated holds the s.*(deprecated = "...") message.
	KeyDeprecated = "x-piri-deprecated"
	// KeySensitive marks sensitive = True values (also "writeOnly").
	KeySensitive = "x-piri-sensitive"
	// KeyOptional marks optional = True values. Without it, an object
	// that isn't required is still present, built from its defaults.
	KeyOptional = "x-piri-optional"
	// KeyK8sType names the Kubernetes or CRD type of s.k8s/s.crd values.
	KeyK8sType = "x-piri-k8s-type"
	// KeyDep names the dependency alias of s.dep values.
	KeyDep = "x-piri-dep"
)

// QuantityPattern matches Kubernetes quantities (as a string).
const QuantityPattern = `^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)(([KMGTPE]i)|[numkMGTPE]|([eE][+-]?[0-9]+))?$`

// formatPatterns are the JSON Schema patterns for piri's string formats.
// email and uri are standard JSON Schema formats and exported as "format".
var formatPatterns = map[string]string{
	"quantity": QuantityPattern,
}

func init() {
	for name, re := range formats {
		if re != nil && name != "email" && name != "uri" {
			formatPatterns[name] = re.String()
		}
	}
}

// ExportJSON compiles a values schema to JSON Schema 2020-12. The output is
// canonical (sorted keys, two-space indentation, trailing newline), so the
// same schema always gives the same bytes: it is published as an OCI layer
// (docs/03 "OCI artifact format"). Packages that ship values.schema.json
// export that file, canonicalized.
func ExportJSON(s *Schema) ([]byte, error) {
	if s.json != nil {
		return s.json.canonical, nil
	}
	x := &exporter{defs: map[string]any{}, names: map[*types.Bundle]map[*types.TypeDef]string{}, depKeys: map[string]string{}}
	root, err := x.node(s)
	if err != nil {
		return nil, err
	}
	root["$schema"] = Draft
	if len(x.defs) > 0 {
		root["$defs"] = x.defs
	}
	out, err := canon.JSON(root)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

type exporter struct {
	defs  map[string]any
	names map[*types.Bundle]map[*types.TypeDef]string
	// depKeys maps an embedded dependency document's canonical JSON to its
	// $defs key, so the same dependency schema is stored once.
	depKeys map[string]string
}

// required reports whether a field must be set: it has no default, isn't
// optional, and isn't built from its defaults (objects) or free (any).
func required(f *Schema) bool {
	return !f.HasDefault && !f.Optional && f.Kind != Object && f.Kind != Any
}

func (x *exporter) node(s *Schema) (map[string]any, error) {
	var m map[string]any
	switch s.Kind {
	case String:
		m = map[string]any{"type": "string"}
		if s.MinLen != nil {
			m["minLength"] = *s.MinLen
		}
		if s.MaxLen != nil {
			m["maxLength"] = *s.MaxLen
		}
		if s.Pattern != nil {
			m["pattern"] = s.Pattern.String()
		}
		switch s.Format {
		case "":
		case "email", "uri":
			m["format"] = s.Format
		default:
			m[KeyFormat] = s.Format
			if p := formatPatterns[s.Format]; p != "" {
				if _, ok := m["pattern"]; ok {
					m["allOf"] = []any{map[string]any{"pattern": p}}
				} else {
					m["pattern"] = p
				}
			}
		}
	case Int, Number:
		t := "integer"
		if s.Kind == Number {
			t = "number"
		}
		m = map[string]any{"type": t}
		if s.Min != nil {
			m["minimum"] = jsonNumber(*s.Min)
		}
		if s.Max != nil {
			m["maximum"] = jsonNumber(*s.Max)
		}
	case Bool:
		m = map[string]any{"type": "boolean"}
	case Enum:
		m = map[string]any{"enum": append([]any(nil), s.EnumValues...)}
	case Any:
		m = map[string]any{}
	case List:
		items, err := x.node(s.Items)
		if err != nil {
			return nil, err
		}
		m = map[string]any{"type": "array", "items": items}
		if s.MinItems != nil {
			m["minItems"] = *s.MinItems
		}
		if s.MaxItems != nil {
			m["maxItems"] = *s.MaxItems
		}
		if s.Unique {
			m["uniqueItems"] = true
		}
	case Map:
		items, err := x.node(s.Items)
		if err != nil {
			return nil, err
		}
		m = map[string]any{"type": "object", "additionalProperties": items}
	case Object:
		if s.json != nil {
			// A dependency that ships values.schema.json, embedded with s.dep.
			ref, err := x.embedDoc(s)
			if err != nil {
				return nil, err
			}
			m = map[string]any{"$ref": ref}
			break
		}
		props := map[string]any{}
		var req []string
		for _, k := range s.FieldOrder {
			f := s.Fields[k]
			p, err := x.node(f)
			if err != nil {
				return nil, err
			}
			props[k] = p
			if required(f) {
				req = append(req, k)
			}
		}
		m = map[string]any{"type": "object", "properties": props, "additionalProperties": s.Additional}
		if len(req) > 0 {
			sort.Strings(req)
			m["required"] = stringsToAny(req)
		}
	case OneOf:
		// piri picks the first alternative that matches (anyOf semantics);
		// oneOf would reject values that match several alternatives.
		alts := make([]any, len(s.Alternatives))
		for i, a := range s.Alternatives {
			n, err := x.node(a)
			if err != nil {
				return nil, err
			}
			alts[i] = n
		}
		m = map[string]any{"anyOf": alts}
	case K8s:
		var err error
		if m, err = x.k8sField(s.k8sBundle, s.K8sField); err != nil {
			return nil, err
		}
		m[KeyK8sType] = s.K8sType
	default:
		return nil, fmt.Errorf("schema: cannot export kind %q", s.Kind)
	}
	if s.DepAlias != "" {
		m[KeyDep] = s.DepAlias
	}
	if s.Doc != "" {
		m["description"] = s.Doc
	}
	if s.Deprecated != "" {
		m["deprecated"] = true
		m[KeyDeprecated] = s.Deprecated
	}
	if s.HasDefault {
		m["default"] = s.Default
	}
	if len(s.Examples) > 0 {
		m["examples"] = s.Examples
	}
	if s.Sensitive {
		m["writeOnly"] = true
		m[KeySensitive] = true
	}
	if s.Optional {
		m[KeyOptional] = true
	}
	return m, nil
}

// embedDoc stores an embedded values.schema.json document under $defs and
// returns the reference to it. Local references inside the document are
// rewritten to its new location.
func (x *exporter) embedDoc(s *Schema) (string, error) {
	doc, err := decodeJSON(s.json.canonical)
	if err != nil {
		return "", err
	}
	key := canonKey(s.json.canonical)
	if k, ok := x.depKeys[key]; ok {
		return "#/$defs/" + k, nil
	}
	base := "dep." + s.DepAlias
	if s.DepAlias == "" {
		base = "dep"
	}
	k := base
	for i := 2; x.defs[k] != nil; i++ {
		k = fmt.Sprintf("%s-%d", base, i)
	}
	if dm, ok := doc.(map[string]any); ok {
		delete(dm, "$schema")
		delete(dm, "$id")
	}
	x.defs[k] = rewriteRefs(doc, "/$defs/"+escapePointer(k))
	x.depKeys[key] = k
	return "#/$defs/" + escapePointer(k), nil
}

func canonKey(b []byte) string { return string(b) }

// k8sField converts a Kubernetes type bundle field. Named types go to $defs.
func (x *exporter) k8sField(b *types.Bundle, f *types.Field) (map[string]any, error) {
	switch f.Kind {
	case types.KindString:
		m := map[string]any{"type": "string"}
		if len(f.Enum) > 0 {
			m["enum"] = stringsToAny(f.Enum)
		}
		if f.Format != "" {
			m["format"] = f.Format
		}
		return m, nil
	case types.KindInteger, types.KindNumber, types.KindBoolean:
		m := map[string]any{"type": f.Kind}
		if f.Format != "" {
			m["format"] = f.Format
		}
		return m, nil
	case types.KindIntOrString:
		return map[string]any{
			"anyOf":                      []any{map[string]any{"type": "integer"}, map[string]any{"type": "string"}},
			"x-kubernetes-int-or-string": true,
		}, nil
	case types.KindQuantity:
		return map[string]any{
			"anyOf": []any{
				map[string]any{"type": "number"},
				map[string]any{"type": "string", "pattern": QuantityPattern},
			},
			"x-kubernetes-int-or-string": true,
			KeyFormat:                    "quantity",
		}, nil
	case types.KindAny:
		return map[string]any{"x-kubernetes-preserve-unknown-fields": true}, nil
	case types.KindArray, types.KindMap:
		items := map[string]any{}
		if f.Items != nil {
			var err error
			if items, err = x.k8sField(b, f.Items); err != nil {
				return nil, err
			}
		}
		if f.Kind == types.KindArray {
			return map[string]any{"type": "array", "items": items}, nil
		}
		return map[string]any{"type": "object", "additionalProperties": items}, nil
	case types.KindObject:
		td := f.Obj
		name := f.Ref
		if td == nil {
			if b == nil {
				return nil, fmt.Errorf("schema: no type bundle for %s", f.Ref)
			}
			td = b.Types[f.Ref]
			if td == nil {
				return nil, fmt.Errorf("schema: unknown Kubernetes type %s", f.Ref)
			}
		} else {
			name = x.typeName(b, td)
		}
		if name == "" {
			return x.typeDef(b, td)
		}
		ref := "#/$defs/" + escapePointer(name)
		if _, ok := x.defs[name]; !ok {
			x.defs[name] = nil // placeholder: types can be recursive
			d, err := x.typeDef(b, td)
			if err != nil {
				return nil, err
			}
			x.defs[name] = d
		}
		return map[string]any{"$ref": ref}, nil
	}
	return nil, fmt.Errorf("schema: unknown Kubernetes field kind %q", f.Kind)
}

// typeName returns the OpenAPI definition name of a named bundle type, or
// "" for inline types (CRD schemas).
func (x *exporter) typeName(b *types.Bundle, td *types.TypeDef) string {
	if b == nil {
		return ""
	}
	names, ok := x.names[b]
	if !ok {
		names = make(map[*types.TypeDef]string, len(b.Types))
		for k, t := range b.Types {
			names[t] = k
		}
		x.names[b] = names
	}
	return names[td]
}

func (x *exporter) typeDef(b *types.Bundle, td *types.TypeDef) (map[string]any, error) {
	m := map[string]any{"type": "object"}
	if len(td.Fields) > 0 {
		props := map[string]any{}
		for k, f := range td.Fields {
			p, err := x.k8sField(b, f)
			if err != nil {
				return nil, err
			}
			props[k] = p
		}
		m["properties"] = props
	}
	// No "required": values validation doesn't check required fields of
	// s.k8s/s.crd values (they are fragments the package completes, and
	// Normalize checks the finished objects), so the export mustn't either.
	if td.Open {
		m["x-kubernetes-preserve-unknown-fields"] = true
	} else {
		m["additionalProperties"] = false
	}
	if td.GVK != nil {
		m["x-kubernetes-group-version-kind"] = []any{map[string]any{
			"group": td.GVK.Group, "version": td.GVK.Version, "kind": td.GVK.Kind,
		}}
	}
	return m, nil
}

// jsonNumber keeps whole numbers integral in the output.
func jsonNumber(f float64) any {
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return int64(f)
	}
	return f
}

func stringsToAny(xs []string) []any {
	out := make([]any, len(xs))
	for i, s := range xs {
		out[i] = s
	}
	return out
}

// escapePointer escapes a JSON Pointer token (RFC 6901).
func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// rewriteRefs prefixes every local "#/..." reference in a document that is
// being moved to the JSON Pointer prefix.
func rewriteRefs(v any, prefix string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if k == "$ref" {
				if s, ok := e.(string); ok && (s == "#" || strings.HasPrefix(s, "#/")) {
					out[k] = "#" + prefix + s[1:]
					continue
				}
			}
			out[k] = rewriteRefs(e, prefix)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = rewriteRefs(e, prefix)
		}
		return out
	}
	return v
}
