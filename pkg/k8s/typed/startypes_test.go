package typed_test

import (
	"testing"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
)

// The anonymous schemas of a CRD are named by path from their kind, as
// written in annotations, and so are their input types.
func TestNestedTypeNames(t *testing.T) {
	b, err := kubedata.Load("1.34")
	if err != nil {
		t.Fatal(err)
	}
	item := &types.TypeDef{Fields: map[string]*types.Field{"name": {Kind: types.KindString}}}
	spec := &types.TypeDef{Fields: map[string]*types.Field{
		"items": {Kind: types.KindArray, Items: &types.Field{Kind: types.KindObject, Obj: item}},
	}}
	widget := &types.TypeDef{
		GVK:    &types.GVK{Group: "example.com", Version: "v1", Kind: "Widget"},
		Fields: map[string]*types.Field{"spec": {Kind: types.KindObject, Obj: spec}},
	}
	conv := typed.NewConverter(b)
	w := conv.ObjectType(widget, "Widget")
	if got := w.SetFieldType("spec", nil).String(); got != `Widget["spec"] | Mapping[str, Any] | None` {
		t.Errorf("spec accepts %s", got)
	}
	s := w.Field("spec", nil).(*typed.ObjectType)
	if got := s.SetFieldType("items", nil).String(); got != `Sequence[Widget["spec.items[]"] | Mapping[str, Any]] | None` {
		t.Errorf("items accepts %s", got)
	}
	if got := conv.KnownObjectType(item); got == nil || got.String() != `Widget["spec.items[]"]` || got.Path() != "spec.items[]" {
		t.Errorf("item type %v", got)
	}
}
