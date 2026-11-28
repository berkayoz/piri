package crd

import (
	"reflect"
	"testing"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/render/canon"
)

const doc = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec:
  group: example.com
  names: {kind: Widget, plural: widgets}
  scope: Cluster
  versions:
    - name: v1alpha1
      served: false
      storage: false
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              required: [size]
              properties:
                size: {x-kubernetes-int-or-string: true}
                mode: {type: string, enum: [fast, slow]}
                copy: {type: boolean}
                extra: {type: object, x-kubernetes-preserve-unknown-fields: true}
                items:
                  type: array
                  items:
                    type: object
                    properties:
                      get: {type: string}
`

func TestTypeDef(t *testing.T) {
	docs, err := canon.DecodeYAML([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(docs[0].(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	if c.Namespaced || len(c.Versions) != 1 || c.Versions[0].Name != "v1" {
		t.Fatalf("parsed %+v", c)
	}
	td := c.TypeDef(c.Versions[0])
	if td.Name != "Widget" || td.Module != "example.com/v1" || *td.GVK != (types.GVK{Group: "example.com", Version: "v1", Kind: "Widget"}) {
		t.Errorf("identity: %s %s %v", td.Name, td.Module, td.GVK)
	}
	if td.Fields["metadata"].Ref == "" {
		t.Error("metadata should be ObjectMeta")
	}
	spec := td.Fields["spec"].Obj
	if spec.Fields["size"].Kind != types.KindIntOrString || !reflect.DeepEqual(spec.Required, []string{"size"}) ||
		!reflect.DeepEqual(spec.Fields["mode"].Enum, []string{"fast", "slow"}) || spec.Fields["extra"].Kind != types.KindAny {
		t.Errorf("spec: %+v", spec.Fields)
	}
	if got := c.MethodClashes(); !reflect.DeepEqual(got, []string{"Widget.v1.spec.copy", "Widget.v1.spec.items.get"}) {
		t.Errorf("clashes = %v", got)
	}

	s := NewSet()
	if err := s.Add("p@1.0.0", []*CRD{c}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("q@1.0.0", []*CRD{c}); err != nil {
		t.Errorf("the same CRD from two packages should be accepted: %v", err)
	}
	c2, _ := Parse(docs[0].(map[string]any))
	c2.Versions[0].Schema = map[string]any{"type": "object"}
	if err := s.Add("q@1.0.0", []*CRD{c2}); err == nil {
		t.Error("a conflicting schema should be an error")
	}
}
