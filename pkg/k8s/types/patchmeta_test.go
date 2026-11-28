package types_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/client-go/kubernetes/scheme"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/types"
)

// TestPatchMetaMatchesGoTypes checks the bundle's merge metadata against
// the struct tags kubectl patch uses, for every built-in kind of the
// Kubernetes minor client-go is built against (test-only dependency).
func TestPatchMetaMatchesGoTypes(t *testing.T) {
	b, err := kubedata.Load("1.37")
	if err != nil {
		t.Fatal(err)
	}
	kinds, fields := 0, 0
	for gvk, typ := range scheme.Scheme.AllKnownTypes() {
		td := b.ForGVK(types.GVK{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind})
		if td == nil || strings.HasSuffix(gvk.Kind, "List") {
			continue
		}
		kinds++
		ours := types.PatchMeta(b, td, false)
		theirs := strategicpatch.PatchMetaFromStruct{T: typ}
		fields += compareMeta(t, gvk.String(), typ, ours, theirs, map[reflect.Type]bool{})
	}
	t.Logf("compared %d kinds, %d fields", kinds, fields)
	if kinds < 50 || fields < 1000 {
		t.Fatalf("compared only %d kinds, %d fields", kinds, fields)
	}
}

func compareMeta(t *testing.T, path string, typ reflect.Type, ours, theirs strategicpatch.LookupPatchMeta, seen map[reflect.Type]bool) int {
	if seen[typ] {
		return 0
	}
	seen[typ] = true
	defer delete(seen, typ)
	n := 0
	for _, f := range jsonFields(typ) {
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		lookup := func(m strategicpatch.LookupPatchMeta) (strategicpatch.LookupPatchMeta, strategicpatch.PatchMeta, error) {
			if ft.Kind() == reflect.Slice && ft.Elem().Kind() != reflect.Uint8 {
				return m.LookupPatchMetadataForSlice(f.name)
			}
			return m.LookupPatchMetadataForStruct(f.name)
		}
		oc, om, oerr := lookup(ours)
		tc, tm, terr := lookup(theirs)
		p := path + "." + f.name
		if terr != nil {
			continue
		}
		n++
		if oerr != nil {
			t.Errorf("%s: %v", p, oerr)
			continue
		}
		bs, gs := strategies(om), strategies(tm)
		if !slices.Equal(bs, gs) || om.GetPatchMergeKey() != tm.GetPatchMergeKey() {
			t.Errorf("%s: bundle has strategy %q key %q, Go types %q key %q", p, bs, om.GetPatchMergeKey(), gs, tm.GetPatchMergeKey())
		}
		et := ft
		if et.Kind() == reflect.Slice || et.Kind() == reflect.Map {
			et = et.Elem()
		}
		for et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if et.Kind() == reflect.Struct && ft.Kind() != reflect.Map {
			n += compareMeta(t, p, et, oc, tc, seen)
		}
	}
	return n
}

type jsonField struct {
	reflect.StructField
	name string
}

func jsonFields(typ reflect.Type) []jsonField {
	if typ.Kind() != reflect.Struct {
		return nil
	}
	var out []jsonField
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag := f.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" || !f.IsExported() {
			continue
		}
		if name == "" && (f.Anonymous || strings.Contains(opts, "inline")) {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		if name == "" {
			continue
		}
		out = append(out, jsonField{f, name})
	}
	return out
}

// strategies drops the empty string a missing patchStrategy tag splits into.
func strategies(m strategicpatch.PatchMeta) []string {
	return slices.DeleteFunc(m.GetPatchStrategies(), func(s string) bool { return s == "" })
}
