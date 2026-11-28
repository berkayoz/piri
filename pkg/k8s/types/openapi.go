package types

import (
	"sort"
	"strings"
)

// OpenAPI schemas are decoded JSON: map[string]any trees. These helpers turn
// them into TypeDefs. They serve both the built-in type generator
// (internal/gen/k8stypes, with "#/components/schemas" references) and CRD
// types (pkg/k8s/crd, whose structural schemas are self-contained).

// Definitions that map to scalar or special field kinds instead of objects.
var specialDefs = map[string]*Field{
	"io.k8s.apimachinery.pkg.api.resource.Quantity":                                         {Kind: KindQuantity},
	"io.k8s.apimachinery.pkg.util.intstr.IntOrString":                                       {Kind: KindIntOrString},
	"io.k8s.apimachinery.pkg.apis.meta.v1.Time":                                             {Kind: KindString, Format: "date-time"},
	"io.k8s.apimachinery.pkg.apis.meta.v1.MicroTime":                                        {Kind: KindString, Format: "date-time"},
	"io.k8s.apimachinery.pkg.runtime.RawExtension":                                          {Kind: KindAny},
	"io.k8s.apimachinery.pkg.apis.meta.v1.FieldsV1":                                         {Kind: KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSON":                         {Kind: KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaPropsOrArray":       {Kind: KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaPropsOrBool":        {Kind: KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaPropsOrStringArray": {Kind: KindAny},
}

// IsSpecialDef reports whether an OpenAPI definition maps to a scalar or
// special field kind instead of an object type.
func IsSpecialDef(name string) bool { return specialDefs[name] != nil }

// ObjectFromOpenAPI converts an object map[string]any. defs resolves $ref targets
// (nil when the map[string]any has none).
func ObjectFromOpenAPI(s map[string]any, defs map[string]map[string]any) *TypeDef {
	td := &TypeDef{}
	if b, _ := s["x-kubernetes-preserve-unknown-fields"].(bool); b {
		td.Open = true
	}
	td.MapType, _ = s["x-kubernetes-map-type"].(string)
	props, _ := s["properties"].(map[string]any)
	if len(props) > 0 {
		td.Fields = map[string]*Field{}
		for k, v := range props {
			ps := v.(map[string]any)
			td.Fields[k] = withMergeMeta(fieldOf(ps, defs), ps)
		}
	}
	if req, ok := s["required"].([]any); ok {
		for _, r := range req {
			td.Required = append(td.Required, r.(string))
		}
		sort.Strings(td.Required)
	}
	return td
}

func refOf(s map[string]any) string {
	if r, ok := s["$ref"].(string); ok {
		return strings.TrimPrefix(r, "#/components/schemas/")
	}
	if all, ok := s["allOf"].([]any); ok && len(all) == 1 {
		return refOf(all[0].(map[string]any))
	}
	return ""
}

func fieldOf(s map[string]any, defs map[string]map[string]any) *Field {
	if ref := refOf(s); ref != "" {
		if sp := specialDefs[ref]; sp != nil {
			c := *sp
			return &c
		}
		target := defs[ref]
		if typ, _ := target["type"].(string); typ != "" && typ != "object" {
			return fieldOf(target, defs)
		}
		if target["properties"] == nil && target["additionalProperties"] == nil {
			return &Field{Kind: KindAny}
		}
		return &Field{Kind: KindObject, Ref: ref}
	}
	if b, _ := s["x-kubernetes-int-or-string"].(bool); b {
		return &Field{Kind: KindIntOrString}
	}
	if f, _ := s["format"].(string); f == "int-or-string" {
		return &Field{Kind: KindIntOrString}
	}
	f := &Field{}
	if fm, ok := s["format"].(string); ok {
		f.Format = fm
	}
	if enum, ok := s["enum"].([]any); ok {
		for _, e := range enum {
			if str, ok := e.(string); ok {
				f.Enum = append(f.Enum, str)
			}
		}
	}
	typ, _ := s["type"].(string)
	switch typ {
	case "string", "integer", "number", "boolean":
		f.Kind = typ
	case "array":
		f.Kind = KindArray
		if items, ok := s["items"].(map[string]any); ok {
			f.Items = fieldOf(items, defs)
		} else {
			f.Items = &Field{Kind: KindAny}
		}
	case "object", "":
		switch {
		case s["properties"] != nil:
			f.Kind = KindObject
			f.Obj = ObjectFromOpenAPI(s, defs)
		case s["additionalProperties"] != nil:
			f.Kind = KindMap
			if ap, ok := s["additionalProperties"].(map[string]any); ok {
				f.Items = fieldOf(ap, defs)
			} else {
				f.Items = &Field{Kind: KindAny}
			}
		default:
			f.Kind = KindAny
		}
	default:
		f.Kind = KindAny
	}
	return f
}

// withMergeMeta copies a property's merge extensions onto its field. They
// sit on the property, next to a $ref or an array type.
func withMergeMeta(f *Field, s map[string]any) *Field {
	f.PatchStrategy, _ = s["x-kubernetes-patch-strategy"].(string)
	f.PatchMergeKey, _ = s["x-kubernetes-patch-merge-key"].(string)
	f.ListType, _ = s["x-kubernetes-list-type"].(string)
	f.MapType, _ = s["x-kubernetes-map-type"].(string)
	switch d := s["default"].(type) {
	case string, bool, float64, int64, int:
		f.Default = d
	}
	if keys, ok := s["x-kubernetes-list-map-keys"].([]any); ok {
		for _, k := range keys {
			if k, ok := k.(string); ok {
				f.ListMapKeys = append(f.ListMapKeys, k)
			}
		}
	}
	return f
}
