package typed_test

import (
	"testing"

	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
)

// The anonymous schemas of a CRD are records named by their kind and
// path; a field accepts the record, its dict shape or None; and a CRD
// kind has one record across converters (each evaluator parses its CRDs
// again).
func TestCRDRecords(t *testing.T) {
	b, err := kubedata.Load("1.34")
	if err != nil {
		t.Fatal(err)
	}
	widget := func() *types.TypeDef {
		item := &types.TypeDef{Fields: map[string]*types.Field{"name": {Kind: types.KindString}}}
		spec := &types.TypeDef{Open: true, Fields: map[string]*types.Field{
			"items": {Kind: types.KindArray, Items: &types.Field{Kind: types.KindObject, Obj: item}},
		}}
		return &types.TypeDef{
			Name:   "Widget",
			GVK:    &types.GVK{Group: "example.com", Version: "v1", Kind: "Widget"},
			Fields: map[string]*types.Field{"spec": {Kind: types.KindObject, Obj: spec}},
		}
	}
	conv := typed.NewConverter(b)
	w := conv.Record(widget())
	if got := w.SetFieldType("spec", nil).String(); got != "WidgetSpec | WidgetSpecDict | None" {
		t.Errorf("spec accepts %s", got)
	}
	spec := w.Field("spec", nil).(*st.Record)
	if got := spec.Field("items", nil).String(); got != "list[WidgetSpecItems]" {
		t.Errorf("items is %s", got)
	}
	if got := spec.SetFieldType("items", nil).String(); got != "Sequence[WidgetSpecItems | WidgetSpecItemsDict] | None" {
		t.Errorf("items accepts %s", got)
	}
	// spec preserves unknown fields: it is open, like its dict shape.
	if got := spec.Field("other", nil); got != st.Any {
		t.Errorf("an unknown field of spec is %v", got)
	}
	if _, assign := spec.ExtraFields(); assign != st.Any {
		t.Errorf("an unknown field of spec accepts %v", assign)
	}
	if got := spec.DictShape().ExtraItems(); got != st.Any {
		t.Errorf("WidgetSpecDict's extra items are %v", got)
	}
	if got := w.Field("other", nil); got != nil {
		t.Errorf("Widget, which is closed, has the field other: %v", got)
	}
	if p, err := st.PathType(w, "spec.items[]", nil); err != nil || p.String() != "WidgetSpecItems" {
		t.Errorf("path type %v, %v", p, err)
	}
	if again := typed.NewConverter(b).Record(widget()); again != w {
		t.Errorf("another converter made another record")
	}
}

// Named types have one record per bundle, with docs.
func TestBundleRecords(t *testing.T) {
	b, err := kubedata.Load("1.34")
	if err != nil {
		t.Fatal(err)
	}
	def := b.Module("core/v1")["Container"]
	r := typed.NewConverter(b).Record(def)
	if r != typed.NewConverter(b).Record(def) {
		t.Fatal("two records")
	}
	if r.Doc() == "" || r.FieldDoc("image") == "" {
		t.Errorf("no docs: %q %q", r.Doc(), r.FieldDoc("image"))
	}
	if got := r.Field("ports", nil).String(); got != "list[ContainerPort]" {
		t.Errorf("ports: %s", got)
	}
	if r.FieldByName("copy") == nil || !r.FieldByName("copy").Method {
		t.Errorf("no copy method")
	}
	d := typed.NewConverter(b).Record(b.Module("apps/v1")["Deployment"])
	if got := d.Field("kind", nil).String(); got != `Literal["Deployment"]` {
		t.Errorf("kind: %s", got)
	}
}
