package types

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/strategicpatch"
)

// PatchMeta returns the strategic merge patch metadata of a kind, read from
// its type, for strategicpatch's *UsingLookupPatchMeta functions. Types
// resolves named types (b.Type, or nil for self-contained CRD schemas).
//
// Built-in kinds use their x-kubernetes-patch-strategy and
// x-kubernetes-patch-merge-key extensions, the same metadata kubectl patch
// reads from the Go struct tags, but for the target Kubernetes minor.
// With listMaps (CRD types, which have no patch extensions), lists with
// x-kubernetes-list-type: map and a single key are merged by that key, as
// server-side apply merges them; other lists are replaced.
func PatchMeta(b *Bundle, td *TypeDef, listMaps bool) strategicpatch.LookupPatchMeta {
	return patchMeta{b: b, f: &Field{Kind: KindObject, Obj: td}, listMaps: listMaps, path: td.Name}
}

type patchMeta struct {
	b        *Bundle
	f        *Field // the value at this point; nil when unknown
	listMaps bool
	path     string
}

func (p patchMeta) Name() string { return p.path }

func (p patchMeta) child(f *Field, key string) patchMeta {
	return patchMeta{b: p.b, f: f, listMaps: p.listMaps, path: p.path + "." + key}
}

// field returns the schema of key inside the current value, or nil when it
// isn't known (free-form values, open objects).
func (p patchMeta) field(key string) (*Field, error) {
	if p.f == nil {
		return nil, nil
	}
	switch p.f.Kind {
	case KindMap:
		return p.f.Items, nil
	case KindObject:
		var td *TypeDef
		if p.f.Obj != nil {
			td = p.f.Obj
		} else if p.b != nil {
			td = p.b.Types[p.f.Ref]
		}
		if td == nil {
			return nil, nil
		}
		if f := td.Fields[key]; f != nil {
			return f, nil
		}
		if td.Open {
			return nil, nil
		}
		return nil, fmt.Errorf("unknown field %q in %s", key, p.path)
	}
	return nil, nil
}

func (p patchMeta) meta(f *Field) strategicpatch.PatchMeta {
	var m strategicpatch.PatchMeta
	if f == nil {
		return m
	}
	switch {
	case f.PatchStrategy != "":
		m.SetPatchStrategies(strings.Split(f.PatchStrategy, ","))
		m.SetPatchMergeKey(f.PatchMergeKey)
	case p.listMaps && f.Kind == KindArray && f.ListType == "map" && len(f.ListMapKeys) == 1:
		m.SetPatchStrategies([]string{"merge"})
		m.SetPatchMergeKey(f.ListMapKeys[0])
	}
	return m
}

func (p patchMeta) LookupPatchMetadataForStruct(key string) (strategicpatch.LookupPatchMeta, strategicpatch.PatchMeta, error) {
	f, err := p.field(key)
	if err != nil {
		return nil, strategicpatch.PatchMeta{}, err
	}
	return p.child(f, key), p.meta(f), nil
}

func (p patchMeta) LookupPatchMetadataForSlice(key string) (strategicpatch.LookupPatchMeta, strategicpatch.PatchMeta, error) {
	f, err := p.field(key)
	if err != nil {
		return nil, strategicpatch.PatchMeta{}, err
	}
	var items *Field
	if f != nil && f.Kind == KindArray {
		items = f.Items
	}
	return p.child(items, key), p.meta(f), nil
}
