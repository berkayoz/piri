// Package merge merges a patch into a Kubernetes object the way
// server-side apply merges an apply configuration into a live object. It
// runs structured-merge-diff, the API server's merge engine, on a schema
// built from piri's type bundles or a CRD's types, following the rules of
// kube-openapi's schemaconv (the API server's OpenAPI conversion):
//
//   - lists: x-kubernetes-list-type map (by all list-map keys) and set
//     merge, atomic and unmarked lists are replaced; without a list type,
//     x-kubernetes-patch-strategy merge (with its merge key) counts as a
//     map or set;
//   - objects and maps merge field by field unless x-kubernetes-map-type
//     is atomic;
//   - free-form values (no schema, preserve-unknown-fields) merge maps
//     and replace lists.
//
// Server-side apply removes fields through field ownership, which a
// single merge doesn't have, so Apply adds deletion: see Apply.
package merge

import (
	"sort"
	"sync"

	"sigs.k8s.io/structured-merge-diff/v6/schema"
	"sigs.k8s.io/structured-merge-diff/v6/typed"

	"piri.dev/piri/pkg/k8s/types"
)

const (
	untypedName = "__untyped_atomic_"
	deducedName = "__untyped_deduced_"
	rootName    = "__piri_root_"
)

// Schema is the merge schema of one kind.
type Schema struct {
	pt typed.ParseableType
}

// Deduced is the schema of kinds without a known type: maps merge, lists
// are replaced.
var Deduced = &Schema{pt: typed.DeducedParseableType}

var cache sync.Map // *types.TypeDef -> *Schema

// For returns the merge schema of a kind's type. b resolves named types;
// it is nil for CRD types, which are self-contained.
func For(b *types.Bundle, td *types.TypeDef) *Schema {
	if s, ok := cache.Load(td); ok {
		return s.(*Schema)
	}
	c := &converter{b: b, s: &schema.Schema{}, named: map[string]bool{}}
	c.add(rootName, c.object(td, td.MapType))
	c.s.Types = append(c.s.Types, untypedDef, deducedDef)
	root := rootName
	s := &Schema{pt: typed.ParseableType{Schema: c.s, TypeRef: schema.TypeRef{NamedType: &root}}}
	cache.Store(td, s)
	return s
}

type converter struct {
	b     *types.Bundle
	s     *schema.Schema
	named map[string]bool
}

func (c *converter) add(name string, a schema.Atom) {
	c.s.Types = append(c.s.Types, schema.TypeDef{Name: name, Atom: a})
}

func named(n string) schema.TypeRef { return schema.TypeRef{NamedType: &n} }

func mapRelationship(mapType string) schema.ElementRelationship {
	switch mapType {
	case "atomic":
		return schema.Atomic
	case "granular":
		return schema.Separable
	}
	return ""
}

// object converts an object type. Fields the type doesn't declare are
// merged as free-form values instead of being rejected: unknown fields
// are reported by Normalize, with locations and suggestions.
func (c *converter) object(td *types.TypeDef, mapType string) schema.Atom {
	m := &schema.Map{ElementType: named(deducedName), ElementRelationship: mapRelationship(mapType)}
	names := make([]string, 0, len(td.Fields))
	for n := range td.Fields {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		f := td.Fields[n]
		m.Fields = append(m.Fields, schema.StructField{Name: n, Type: c.ref(f), Default: f.Default})
	}
	return schema.Atom{Map: m}
}

func (c *converter) ref(f *types.Field) schema.TypeRef {
	if f == nil {
		return named(deducedName)
	}
	switch f.Kind {
	case types.KindObject:
		if f.Obj != nil {
			mt := f.MapType
			if mt == "" {
				mt = f.Obj.MapType
			}
			return schema.TypeRef{Inlined: c.object(f.Obj, mt)}
		}
		if c.b == nil || c.b.Type(f) == nil {
			return named(deducedName)
		}
		td := c.b.Type(f)
		if !c.named[f.Ref] {
			c.named[f.Ref] = true
			c.add(f.Ref, c.object(td, td.MapType))
		}
		tr := named(f.Ref)
		if rel := mapRelationship(f.MapType); rel != "" {
			tr.ElementRelationship = &rel
		}
		return tr
	case types.KindMap:
		return schema.TypeRef{Inlined: schema.Atom{Map: &schema.Map{ElementType: c.ref(f.Items), ElementRelationship: mapRelationship(f.MapType)}}}
	case types.KindArray:
		l := &schema.List{ElementType: named(untypedName), ElementRelationship: schema.Atomic}
		if f.Items != nil {
			l.ElementType = c.ref(f.Items)
		}
		switch {
		case f.ListType == "map":
			l.ElementRelationship, l.Keys = schema.Associative, f.ListMapKeys
		case f.ListType == "set":
			l.ElementRelationship = schema.Associative
		case f.ListType == "" && (f.PatchStrategy == "merge" || f.PatchStrategy == "merge,retainKeys"):
			l.ElementRelationship = schema.Associative
			if f.PatchMergeKey != "" {
				l.Keys = []string{f.PatchMergeKey}
			}
		}
		return schema.TypeRef{Inlined: schema.Atom{List: l}}
	case types.KindAny:
		return named(deducedName)
	}
	// Scalars are replaced whatever their type; their types are checked by
	// Normalize, not here.
	return named(untypedName)
}

func scalarPtr(s schema.Scalar) *schema.Scalar { return &s }

// The common types of schemaconv (smd.go).
var (
	untypedDef = schema.TypeDef{Name: untypedName, Atom: schema.Atom{
		Scalar: scalarPtr("untyped"),
		List:   &schema.List{ElementType: named(untypedName), ElementRelationship: schema.Atomic},
		Map:    &schema.Map{ElementType: named(untypedName), ElementRelationship: schema.Atomic},
	}}
	deducedDef = schema.TypeDef{Name: deducedName, Atom: schema.Atom{
		Scalar: scalarPtr("untyped"),
		List:   &schema.List{ElementType: named(untypedName), ElementRelationship: schema.Atomic},
		Map:    &schema.Map{ElementType: named(deducedName), ElementRelationship: schema.Separable},
	}}
)
