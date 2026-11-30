package types

import "testing"

func TestDocsFromOpenAPI(t *testing.T) {
	// A CRD-style structural schema: inline objects under a list and a map.
	s := map[string]any{
		"description": " A widget. ",
		"properties": map[string]any{
			"spec": map[string]any{
				"description": "Spec of the widget.",
				"type":        "object",
				"properties": map[string]any{
					"ports": map[string]any{
						"description": "Ports to expose.",
						"type":        "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"port": map[string]any{"type": "integer", "description": "Port number."},
							},
						},
					},
					"byName": map[string]any{
						"type": "object",
						"additionalProperties": map[string]any{
							"type":       "object",
							"properties": map[string]any{"x": map[string]any{"description": "An x."}},
						},
					},
					"undocumented": map[string]any{"type": "string"},
				},
			},
			"ref": map[string]any{
				"description": "A reference.",
				"allOf":       []any{map[string]any{"$ref": "#/components/schemas/a.b.v1.Other"}},
			},
		},
	}
	d := DocsFromOpenAPI(s)
	if d.Doc != "A widget." {
		t.Errorf("doc = %q", d.Doc)
	}
	spec := d.Field("spec")
	if spec.Doc != "Spec of the widget." {
		t.Errorf("spec doc = %q", spec.Doc)
	}
	if got := spec.Field("ports").Field("port").Doc; got != "Port number." {
		t.Errorf("ports[].port doc = %q", got)
	}
	if got := spec.Field("byName").Field("x").Doc; got != "An x." {
		t.Errorf("byName{}.x doc = %q", got)
	}
	if spec.Field("undocumented") != nil {
		t.Error("undocumented field has docs")
	}
	if r := d.Field("ref"); r.Doc != "A reference." || r.Fields != nil {
		t.Errorf("ref docs = %+v", r)
	}
}
