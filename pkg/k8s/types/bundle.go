// Package types holds the compact Kubernetes type bundle that piri's @k8s
// constructors are built from. The bundle is produced from the upstream
// OpenAPI v3 spec by internal/gen/k8stypes and embedded in the binary.
package types

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"sort"
)

// Field kinds.
const (
	KindString      = "string"
	KindInteger     = "integer"
	KindNumber      = "number"
	KindBoolean     = "boolean"
	KindIntOrString = "int-or-string"
	KindQuantity    = "quantity"
	KindAny         = "any"
	KindArray       = "array"
	KindMap         = "map"
	KindObject      = "object"
)

// GVK is a group/version/kind triple.
type GVK struct {
	Group   string `json:"group"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
}

// APIVersion returns "group/version" or "version" for the core group.
func (g GVK) APIVersion() string {
	if g.Group == "" {
		return g.Version
	}
	return g.Group + "/" + g.Version
}

func (g GVK) String() string { return g.APIVersion() + "/" + g.Kind }

// TypeDef describes an object schema.
type TypeDef struct {
	// Name is the short type name exported to Starlark (e.g. "Deployment").
	Name string `json:"name"`
	// Module is the @k8s module path (e.g. "apps/v1"); empty for inline types.
	Module string `json:"module,omitempty"`
	// GVK is set for top-level kinds.
	GVK *GVK `json:"gvk,omitempty"`
	// Fields maps field name to schema.
	Fields map[string]*Field `json:"fields,omitempty"`
	// Required field names.
	Required []string `json:"required,omitempty"`
	// Open means unknown fields are accepted (x-kubernetes-preserve-unknown-fields).
	Open bool `json:"open,omitempty"`
	// MapType is x-kubernetes-map-type ("atomic" or "granular").
	MapType string `json:"mt,omitempty"`

	// Docs and Source document the kind of a CRD (pkg/k8s/crd): the
	// descriptions of its schema, and Markdown that says where the CRD
	// is defined. They are not part of bundles.
	Docs   *Docs  `json:"-"`
	Source string `json:"-"`
}

// Field is the schema of a single value.
type Field struct {
	Kind   string   `json:"k"`
	Ref    string   `json:"ref,omitempty"`   // KindObject: named type
	Obj    *TypeDef `json:"obj,omitempty"`   // KindObject: inline type
	Items  *Field   `json:"items,omitempty"` // KindArray element / KindMap value
	Enum   []string `json:"enum,omitempty"`
	Format string   `json:"fmt,omitempty"`

	// Merge metadata of a field, as server-side apply reads it from
	// OpenAPI (pkg/k8s/merge): x-kubernetes-list-type and -list-map-keys,
	// x-kubernetes-patch-strategy and -patch-merge-key (used when a list
	// has no list type), x-kubernetes-map-type, and a scalar default
	// (which fills a missing list-map key).
	PatchStrategy string   `json:"ps,omitempty"`
	PatchMergeKey string   `json:"pmk,omitempty"`
	ListType      string   `json:"lt,omitempty"`
	ListMapKeys   []string `json:"lmk,omitempty"`
	MapType       string   `json:"mt,omitempty"`
	Default       any      `json:"def,omitempty"`
}

// Resource is an API resource that can be created in a cluster.
type Resource struct {
	GVK
	Plural     string `json:"plural"`
	Namespaced bool   `json:"namespaced"`
}

// Bundle is the full type data for one Kubernetes minor version.
type Bundle struct {
	KubeVersion string              `json:"kubeVersion"`
	Types       map[string]*TypeDef `json:"types"` // keyed by OpenAPI definition name
	Resources   []Resource          `json:"resources"`

	byModule map[string]map[string]*TypeDef
	byGVK    map[GVK]*TypeDef
	resByGK  map[string]*Resource
}

// Type resolves a field's object type (named or inline).
func (b *Bundle) Type(f *Field) *TypeDef {
	if f.Obj != nil {
		return f.Obj
	}
	return b.Types[f.Ref]
}

// Modules returns the sorted list of @k8s module paths.
func (b *Bundle) Modules() []string {
	out := make([]string, 0, len(b.byModule))
	for m := range b.byModule {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// Module returns the exported types of an @k8s module, or nil.
func (b *Bundle) Module(path string) map[string]*TypeDef { return b.byModule[path] }

// ForGVK returns the type of a top-level kind.
func (b *Bundle) ForGVK(g GVK) *TypeDef { return b.byGVK[g] }

// Resource looks up a resource by apiVersion and kind.
func (b *Bundle) Resource(apiVersion, kind string) *Resource {
	return b.resByGK[apiVersion+"/"+kind]
}

func (b *Bundle) index() {
	b.byModule = map[string]map[string]*TypeDef{}
	b.byGVK = map[GVK]*TypeDef{}
	b.resByGK = map[string]*Resource{}
	for _, t := range b.Types {
		if t.Module != "" {
			m := b.byModule[t.Module]
			if m == nil {
				m = map[string]*TypeDef{}
				b.byModule[t.Module] = m
			}
			m[t.Name] = t
		}
		if t.GVK != nil {
			b.byGVK[*t.GVK] = t
		}
	}
	for i := range b.Resources {
		r := &b.Resources[i]
		b.resByGK[r.APIVersion()+"/"+r.Kind] = r
	}
}

// Decode parses a gzipped JSON bundle.
func Decode(r io.Reader) (*Bundle, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	var b Bundle
	if err := json.NewDecoder(zr).Decode(&b); err != nil {
		return nil, err
	}
	b.index()
	return &b, nil
}

// Encode writes the bundle as deterministic gzipped JSON.
func Encode(w io.Writer, b *Bundle) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(b); err != nil { // encoding/json sorts map keys
		return err
	}
	zw, _ := gzip.NewWriterLevel(w, gzip.BestCompression) // no header timestamp: deterministic
	if _, err := zw.Write(buf.Bytes()); err != nil {
		return err
	}
	return zw.Close()
}

// Fingerprint returns a canonical encoding of a type, for equality checks.
func Fingerprint(t *TypeDef) (string, error) {
	b, err := json.Marshal(t)
	return string(b), err
}
