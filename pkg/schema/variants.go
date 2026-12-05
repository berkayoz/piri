package schema

import (
	"encoding/json"

	"piri.dev/piri/pkg/render/canon"
)

// Variants of an exported JSON Schema, for editors (yaml-language-server
// and others) to check values files with.

// PartialJSON returns the JSON Schema of a values layer: an exported
// values schema (ExportJSON) without its "required" keywords, since a
// layer (a Release file's spec.valuesFiles, or spec.values over them) is
// merged with others and need not set every required value.
func PartialJSON(exported []byte) ([]byte, error) {
	var root any
	if err := json.Unmarshal(exported, &root); err != nil {
		return nil, err
	}
	dropRequired(root)
	out, err := canon.JSON(root)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// dropRequired removes "required" from the schema s and the schemas
// within it.
func dropRequired(s any) {
	m, ok := s.(map[string]any)
	if !ok {
		return
	}
	delete(m, "required")
	for k, v := range m {
		switch k {
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas":
			if props, ok := v.(map[string]any); ok {
				for _, p := range props {
					dropRequired(p)
				}
			}
		case "items", "additionalProperties", "unevaluatedProperties", "unevaluatedItems",
			"propertyNames", "contains", "not", "if", "then", "else":
			dropRequired(v)
		case "allOf", "anyOf", "oneOf", "prefixItems":
			if l, ok := v.([]any); ok {
				for _, x := range l {
					dropRequired(x)
				}
			}
		}
	}
}

// ReleaseJSON returns the JSON Schema of a Release file (docs/07) of the
// package whose values schemas are at the URI references values (the
// full schema) and partial (PartialJSON). spec.values is checked against
// the full schema, or the partial one if the file has spec.valuesFiles,
// whose layers it is merged over.
func ReleaseJSON(values, partial string) []byte {
	str := map[string]any{"type": "string"}
	boolean := map[string]any{"type": "boolean"}
	duration := map[string]any{"type": "string", "pattern": `^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`}
	doc := map[string]any{
		"$schema": Draft,
		"title":   "piri Release",
		"type":    "object",
		"properties": map[string]any{
			"apiVersion": map[string]any{"const": "piri.dev/v1alpha1"},
			"kind":       map[string]any{"const": "Release"},
			"metadata": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":      map[string]any{"type": "string", "pattern": `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, "maxLength": 53},
					"namespace": str,
				},
				"required":             []any{"name"},
				"additionalProperties": false,
			},
			"spec": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"package":     map[string]any{"type": "string", "minLength": 1, "description": "The package: a directory, an archive, or oci://registry/repo:tag."},
					"version":     map[string]any{"type": "string", "description": "A version constraint for an oci:// package without a tag."},
					"valuesFiles": map[string]any{"type": "array", "items": str, "description": "Values layers, relative to this file, merged in order."},
					"values":      map[string]any{"description": "Values merged over spec.valuesFiles."},
					"transforms":  map[string]any{"type": "array"},
					"policy":      map[string]any{"type": "object"},
					"apply": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"timeout":        duration,
							"atomic":         boolean,
							"forceConflicts": boolean,
							"prune":          boolean,
						},
						"additionalProperties": false,
					},
					"history": map[string]any{
						"type":                 "object",
						"properties":           map[string]any{"max": map[string]any{"type": "integer", "minimum": 0}},
						"additionalProperties": false,
					},
				},
				"required":             []any{"package"},
				"additionalProperties": false,
				"if":                   map[string]any{"required": []any{"valuesFiles"}},
				"then":                 map[string]any{"properties": map[string]any{"values": map[string]any{"$ref": partial}}},
				"else":                 map[string]any{"properties": map[string]any{"values": map[string]any{"$ref": values}}},
			},
		},
		"required":             []any{"apiVersion", "kind", "metadata", "spec"},
		"additionalProperties": false,
	}
	out, err := canon.JSON(doc)
	if err != nil {
		panic(err) // a literal document
	}
	return []byte(out)
}
