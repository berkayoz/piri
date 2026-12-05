// Package crd turns CustomResourceDefinitions into piri types: the @crd
// constructors (docs/04 "@crd: CRD constructors"), s.crd() schemas, scopes
// for namespace defaulting and the schemas Normalize validates against.
package crd

import (
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render/canon"
)

// objectMetaRef is the bundle type CRD objects use for metadata. CRD
// schemas leave metadata unspecified; the API server applies ObjectMeta.
const objectMetaRef = "io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta"

// CRD is one CustomResourceDefinition shipped by a package
// (spec.crds.install or spec.crds.typesOnly in piri.yaml).
type CRD struct {
	File  string
	Index int // document index within File
	// Line is the line of File at which the CRD's document starts, and
	// Path the file's absolute name, if the package is a directory.
	Line    int
	Path    string
	Object  map[string]any
	Install bool

	Group      string
	Kind       string
	Namespaced bool
	// Versions are the served versions, in CRD order.
	Versions []Version
}

// Version is one served version of a CRD.
type Version struct {
	Name   string
	Schema map[string]any // openAPIV3Schema; nil if absent
}

// sourceDoc says in Markdown where the CRD is defined, with a link to
// its document if the file is on disk.
func (c *CRD) sourceDoc() string {
	if c.Path == "" {
		return "Defined by the CRD in `" + c.Source() + "`."
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(c.Path), Fragment: fmt.Sprintf("L%d", max(c.Line, 1))}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	return fmt.Sprintf("Defined by the CRD in [%s](%s).", c.Source(), u.String())
}

// Source is "file" or "file#n" for the n-th document.
func (c *CRD) Source() string {
	if c.Index > 0 {
		return fmt.Sprintf("%s#%d", c.File, c.Index+1)
	}
	return c.File
}

// Load reads the CRDs a package's manifest lists. A pattern that matches no
// file is an error, so a typo doesn't silently drop CRDs.
func Load(pkg *pkgsrc.Package) ([]*CRD, error) {
	spec := pkg.Manifest.Spec.CRDs
	var out []*CRD
	seen := map[string]bool{}
	for _, group := range []struct {
		field    string
		patterns []string
		install  bool
	}{{"spec.crds.install", spec.Install, true}, {"spec.crds.typesOnly", spec.TypesOnly, false}} {
		for _, pat := range group.patterns {
			files, err := pkg.Glob(pat)
			if err != nil {
				return nil, fmt.Errorf("%s: %v", group.field, err)
			}
			if len(files) == 0 {
				return nil, fmt.Errorf("%s: pattern %q matches no files", group.field, pat)
			}
			for _, f := range files {
				if seen[f] {
					continue
				}
				seen[f] = true
				crds, err := readFile(pkg, f, group.install)
				if err != nil {
					return nil, fmt.Errorf("%s: %v", group.field, err)
				}
				out = append(out, crds...)
			}
		}
	}
	return out, nil
}

func readFile(pkg *pkgsrc.Package, file string, install bool) ([]*CRD, error) {
	data, err := pkg.ReadFile(file)
	if err != nil {
		return nil, err
	}
	docs, err := canon.DecodeYAML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	starts := docStarts(data)
	var out []*CRD
	for i, d := range docs {
		if d == nil {
			continue
		}
		m, ok := d.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: document %d is not an object", file, i+1)
		}
		c, err := Parse(m)
		if err != nil {
			return nil, fmt.Errorf("%s: document %d: %v", file, i+1, err)
		}
		c.File, c.Index, c.Install = file, i, install
		if i < len(starts) {
			c.Line = starts[i]
		}
		if pkg.Dir != "" {
			c.Path = filepath.Join(pkg.Dir, filepath.FromSlash(file))
		}
		out = append(out, c)
	}
	return out, nil
}

// docStarts returns the first line (1-based) of each document of a YAML
// stream: the line after each "---" separator, and line 1 for the first
// document unless the stream starts with a separator.
func docStarts(data []byte) []int {
	var starts []int
	for i, l := range strings.Split(string(data), "\n") {
		sep := l == "---" || strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "---\t") || strings.HasPrefix(l, "---#")
		switch {
		case sep:
			starts = append(starts, i+2)
		case i == 0:
			starts = append(starts, 1)
		}
	}
	return starts
}

// Parse reads the group, kind, scope and served versions of a CRD object.
func Parse(m map[string]any) (*CRD, error) {
	if m["apiVersion"] != "apiextensions.k8s.io/v1" || m["kind"] != "CustomResourceDefinition" {
		return nil, fmt.Errorf("is %v %v, want apiextensions.k8s.io/v1 CustomResourceDefinition", m["apiVersion"], m["kind"])
	}
	c := &CRD{Object: m}
	spec, _ := m["spec"].(map[string]any)
	names, _ := spec["names"].(map[string]any)
	c.Group, _ = spec["group"].(string)
	c.Kind, _ = names["kind"].(string)
	if c.Group == "" || c.Kind == "" {
		return nil, fmt.Errorf("spec.group and spec.names.kind are required")
	}
	switch scope, _ := spec["scope"].(string); scope {
	case "Namespaced":
		c.Namespaced = true
	case "Cluster":
	default:
		return nil, fmt.Errorf("spec.scope must be Namespaced or Cluster, got %q", scope)
	}
	vs, _ := spec["versions"].([]any)
	for _, v := range vs {
		vm, _ := v.(map[string]any)
		name, _ := vm["name"].(string)
		if name == "" {
			continue
		}
		if served, ok := vm["served"].(bool); ok && !served {
			continue
		}
		ver := Version{Name: name}
		if sch, ok := vm["schema"].(map[string]any); ok {
			ver.Schema, _ = sch["openAPIV3Schema"].(map[string]any)
		}
		c.Versions = append(c.Versions, ver)
	}
	if len(c.Versions) == 0 {
		return nil, fmt.Errorf("spec.versions lists no served version")
	}
	return c, nil
}

// TypeDef builds the type of one served version. Fields follow the CRD's
// structural schema; metadata is ObjectMeta, as the API server enforces.
// A version without a schema accepts any fields.
func (c *CRD) TypeDef(v Version) *types.TypeDef {
	gvk := &types.GVK{Group: c.Group, Version: v.Name, Kind: c.Kind}
	var td *types.TypeDef
	if v.Schema == nil {
		td = &types.TypeDef{Open: true}
	} else {
		td = types.ObjectFromOpenAPI(v.Schema, nil)
	}
	td.Name, td.Module, td.GVK = c.Kind, c.Group+"/"+v.Name, gvk
	if v.Schema != nil {
		td.Docs = types.DocsFromOpenAPI(v.Schema)
	}
	td.Source = c.sourceDoc()
	if td.Fields == nil {
		td.Fields = map[string]*types.Field{}
	}
	td.Fields["apiVersion"] = &types.Field{Kind: types.KindString}
	td.Fields["kind"] = &types.Field{Kind: types.KindString}
	td.Fields["metadata"] = &types.Field{Kind: types.KindObject, Ref: objectMetaRef}
	return td
}

// Set is the CRD types visible to one package: its own CRDs plus those of
// its direct dependencies (docs/04).
type Set struct {
	byModule map[string]map[string]*types.TypeDef
	byGVK    map[types.GVK]*types.TypeDef
	origin   map[types.GVK]string
	scopes   map[string]bool // "apiVersion/Kind" -> namespaced
}

// NewSet returns an empty set.
func NewSet() *Set {
	return &Set{
		byModule: map[string]map[string]*types.TypeDef{},
		byGVK:    map[types.GVK]*types.TypeDef{},
		origin:   map[types.GVK]string{},
		scopes:   map[string]bool{},
	}
}

// Add registers the served versions of crds. origin names where they come
// from (e.g. "redis@1.0.0 crds/x.yaml") for conflict errors. Two CRDs that
// define the same group/version/kind are an error unless their schemas are
// identical (the same CRD shipped by two packages).
func (s *Set) Add(origin string, crds []*CRD) error {
	for _, c := range crds {
		for _, v := range c.Versions {
			td := c.TypeDef(v)
			g := *td.GVK
			if prev, ok := s.byGVK[g]; ok {
				if !sameDef(prev, td) {
					return fmt.Errorf("%s: %s is also defined, with a different schema, by %s", origin+" "+c.Source(), g, s.origin[g])
				}
				continue
			}
			mod := s.byModule[td.Module]
			if mod == nil {
				mod = map[string]*types.TypeDef{}
				s.byModule[td.Module] = mod
			}
			mod[td.Name] = td
			s.byGVK[g] = td
			s.origin[g] = origin + " " + c.Source()
			s.scopes[g.APIVersion()+"/"+g.Kind] = c.Namespaced
		}
	}
	return nil
}

// AddSet adds every type of other (types are shared, not copied).
func (s *Set) AddSet(other *Set) error {
	for g, td := range other.byGVK {
		if prev, ok := s.byGVK[g]; ok {
			if prev != td && !sameDef(prev, td) {
				return fmt.Errorf("%s: defined with different schemas by %s and %s", g, s.origin[g], other.origin[g])
			}
			continue
		}
		mod := s.byModule[td.Module]
		if mod == nil {
			mod = map[string]*types.TypeDef{}
			s.byModule[td.Module] = mod
		}
		mod[td.Name] = td
		s.byGVK[g] = td
		s.origin[g] = other.origin[g]
		s.scopes[g.APIVersion()+"/"+g.Kind] = other.scopes[g.APIVersion()+"/"+g.Kind]
	}
	return nil
}

// Module returns the kinds exported by @crd//<group>/<version>, or nil.
func (s *Set) Module(path string) map[string]*types.TypeDef { return s.byModule[path] }

// Modules lists the @crd module paths.
func (s *Set) Modules() []string {
	out := make([]string, 0, len(s.byModule))
	for m := range s.byModule {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// ForGVK returns the type of a custom kind, or nil.
func (s *Set) ForGVK(g types.GVK) *types.TypeDef { return s.byGVK[g] }

// Scopes calls fn for every custom kind with its scope, in sorted order.
func (s *Set) Scopes(fn func(apiVersion, kind string, namespaced bool)) {
	gvks := make([]types.GVK, 0, len(s.byGVK))
	for g := range s.byGVK {
		gvks = append(gvks, g)
	}
	sort.Slice(gvks, func(i, j int) bool { return gvks[i].String() < gvks[j].String() })
	for _, g := range gvks {
		fn(g.APIVersion(), g.Kind, s.scopes[g.APIVersion()+"/"+g.Kind])
	}
}

func sameDef(a, b *types.TypeDef) bool {
	ja, err1 := types.Fingerprint(a)
	jb, err2 := types.Fingerprint(b)
	return err1 == nil && err2 == nil && ja == jb
}

// shadowed are the object methods a field of the same name hides.
var shadowed = map[string]bool{"get": true, "copy": true, "merge": true, "to_dict": true}

// MethodClashes lists fields of the CRD's types named like an object
// method (get, copy, merge, to_dict). Fields win, so obj.copy is the
// field; @std//objects provides the methods as functions.
func (c *CRD) MethodClashes() []string {
	var out []string
	for _, v := range c.Versions {
		td := c.TypeDef(v)
		walkFields(td, c.Kind+"."+v.Name, &out, 0)
	}
	sort.Strings(out)
	return out
}

func walkFields(td *types.TypeDef, path string, out *[]string, depth int) {
	if td == nil || depth > 32 {
		return
	}
	for name, f := range td.Fields {
		p := path + "." + name
		if shadowed[name] {
			*out = append(*out, p)
		}
		for f != nil && (f.Kind == types.KindArray || f.Kind == types.KindMap) {
			f = f.Items
		}
		if f != nil && f.Obj != nil {
			walkFields(f.Obj, p, out, depth+1)
		}
	}
}
