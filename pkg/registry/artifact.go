// Package registry pushes and pulls piri packages as OCI artifacts
// (docs/03 "OCI artifact format") with oras-go, and keeps fetched blobs
// in the content-addressed cache.
package registry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
)

// Media types (docs/03). The piri.dev name is provisional (docs/12 open
// question 1); every name lives here.
const (
	ArtifactType     = "application/vnd.piri.package.v1"
	ConfigMediaType  = "application/vnd.piri.package.config.v1+json"
	ContentMediaType = "application/vnd.piri.package.content.v1.tar+gzip"
	SchemaMediaType  = "application/vnd.piri.package.schema.v1+json"
	ReadmeMediaType  = "text/markdown"

	// HelmConfigMediaType is the config media type of Helm charts.
	HelmConfigMediaType = "application/vnd.cncf.helm.config.v1+json"
	SchemaFileName      = "values.schema.json"
	// AnnotationSchemaKubeVersion on the schema layer names the Kubernetes
	// version whose types the exported schema embeds.
	AnnotationSchemaKubeVersion = "dev.piri.schema.kube-version"
	ReadmeFileName              = "README.md"
	maxManifestSize             = 4 << 20
	maxConfigSize               = 4 << 20
	maxSchemaSize               = 16 << 20
	maxReadmeSize               = 4 << 20
	annotationTitle             = ocispec.AnnotationTitle
	annotationCreated           = ocispec.AnnotationCreated
)

// Config is the artifact config blob: piri.yaml as JSON plus the embedded
// lockfile, so a package's metadata and dependencies can be read without
// downloading or evaluating its code (docs/01 principle 3).
type Config struct {
	Manifest json.RawMessage `json:"manifest"`
	Lock     *lock.File      `json:"lock,omitempty"`
}

// Input is what a published package is built from.
type Input struct {
	Archive      *archive.Archive
	ManifestYAML []byte // the package's piri.yaml as written
	Lock         *lock.File
	Schema       []byte // exported JSON Schema (application packages)
	// SchemaKubeVersion is the Kubernetes version whose types the schema
	// embeds (s.k8s, s.crd); recorded as a layer annotation.
	SchemaKubeVersion string
	Readme            []byte
	Created           time.Time
}

// Artifact is a built OCI artifact: a manifest and the blobs it references.
type Artifact struct {
	Manifest   []byte
	Descriptor ocispec.Descriptor
	Blobs      map[digest.Digest][]byte
	Layers     []ocispec.Descriptor // config first, then layers
	Content    ocispec.Descriptor   // the package archive layer
}

// Build assembles the artifact. Equal inputs give an equal manifest.
func Build(in Input) (*Artifact, error) {
	m, err := manifest.Parse(in.ManifestYAML)
	if err != nil {
		return nil, err
	}
	mj, err := yamlToJSON(in.ManifestYAML)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", manifest.FileName, err)
	}
	cfg, err := json.Marshal(Config{Manifest: mj, Lock: in.Lock})
	if err != nil {
		return nil, err
	}
	a := &Artifact{Blobs: map[digest.Digest][]byte{}}
	add := func(mediaType string, data []byte, title string) ocispec.Descriptor {
		d := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data))}
		if title != "" {
			d.Annotations = map[string]string{annotationTitle: title}
		}
		a.Blobs[d.Digest] = data
		return d
	}
	om := ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: ArtifactType,
		Config:       add(ConfigMediaType, cfg, ""),
	}
	a.Content = add(ContentMediaType, in.Archive.Data, archive.FileName(m.Metadata.Name, m.Metadata.Version))
	om.Layers = append(om.Layers, a.Content)
	if in.Schema != nil {
		d := add(SchemaMediaType, in.Schema, SchemaFileName)
		if in.SchemaKubeVersion != "" {
			d.Annotations[AnnotationSchemaKubeVersion] = in.SchemaKubeVersion
		}
		om.Layers = append(om.Layers, d)
	}
	if in.Readme != nil {
		om.Layers = append(om.Layers, add(ReadmeMediaType, in.Readme, ReadmeFileName))
	}
	om.Annotations = Annotations(m, in.Created)
	a.Layers = append([]ocispec.Descriptor{om.Config}, om.Layers...)
	if a.Manifest, err = json.Marshal(om); err != nil {
		return nil, err
	}
	a.Descriptor = ocispec.Descriptor{
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: ArtifactType,
		Digest:       digest.FromBytes(a.Manifest),
		Size:         int64(len(a.Manifest)),
	}
	return a, nil
}

// Annotations are the standard OCI annotations set from the manifest
// (docs/03): title, version, source, licenses, description, created.
func Annotations(m *manifest.Manifest, created time.Time) map[string]string {
	an := map[string]string{
		ocispec.AnnotationTitle:   m.Metadata.Name,
		ocispec.AnnotationVersion: m.Metadata.Version,
		annotationCreated:         created.UTC().Format(time.RFC3339),
	}
	set := func(k, v string) {
		if v != "" {
			an[k] = v
		}
	}
	if len(m.Metadata.Sources) > 0 {
		set(ocispec.AnnotationSource, m.Metadata.Sources[0])
	}
	set(ocispec.AnnotationURL, m.Metadata.Home)
	set(ocispec.AnnotationLicenses, m.Metadata.License)
	set(ocispec.AnnotationDescription, m.Metadata.Description)
	return an
}

// yamlToJSON converts piri.yaml to JSON with sorted keys.
func yamlToJSON(data []byte) (json.RawMessage, error) {
	var v any
	if err := yaml.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	v, err := jsonable(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

func jsonable(v any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(x))
		for _, k := range keys {
			e, err := jsonable(x[k])
			if err != nil {
				return nil, err
			}
			out[k] = e
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			var err error
			if out[i], err = jsonable(e); err != nil {
				return nil, err
			}
		}
		return out, nil
	case string, bool, int, int64, float64, nil:
		return x, nil
	case uint64:
		return x, nil
	}
	return nil, fmt.Errorf("unsupported value %v (%T)", v, v)
}

// Package is a fetched package manifest and config (no code).
type Package struct {
	Ref      Ref // pinned: Digest is the manifest digest
	OCI      ocispec.Manifest
	Raw      []byte
	Manifest *manifest.Manifest
	Lock     *lock.File
}

// Digest is the package's OCI manifest digest.
func (p *Package) Digest() string { return p.Ref.Digest }

// Layer returns the first layer with a media type, or nil.
func (p *Package) Layer(mediaType string) *ocispec.Descriptor {
	for i := range p.OCI.Layers {
		if p.OCI.Layers[i].MediaType == mediaType {
			return &p.OCI.Layers[i]
		}
	}
	return nil
}

// parsePackage checks that an OCI manifest is a piri package and decodes
// its config.
func parsePackage(ref Ref, raw, cfg []byte) (*Package, error) {
	var om ocispec.Manifest
	if err := json.Unmarshal(raw, &om); err != nil {
		return nil, fmt.Errorf("%s: bad OCI manifest: %v", ref, err)
	}
	p := &Package{Ref: ref, OCI: om, Raw: raw}
	if cfg == nil {
		return p, nil
	}
	var c Config
	if err := json.Unmarshal(cfg, &c); err != nil {
		return nil, fmt.Errorf("%s: bad package config: %v", ref, err)
	}
	m, err := manifest.Parse(c.Manifest)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", ref, err)
	}
	if c.Lock != nil {
		if err := c.Lock.Validate(); err != nil {
			return nil, fmt.Errorf("%s: embedded %v", ref, err)
		}
	}
	p.Manifest, p.Lock = m, c.Lock
	return p, nil
}

// checkPackageManifest reports whether an OCI manifest is a piri package.
func checkPackageManifest(ref Ref, om *ocispec.Manifest) error {
	if om.MediaType != "" && om.MediaType != ocispec.MediaTypeImageManifest {
		return fmt.Errorf("%s is not a piri package (manifest media type %s)", ref, om.MediaType)
	}
	if om.Config.MediaType != ConfigMediaType {
		if om.Config.MediaType == HelmConfigMediaType {
			return fmt.Errorf("%s is a Helm chart, not a piri package; use it as a helm: dependency", ref)
		}
		return fmt.Errorf("%s is not a piri package (config media type %s)", ref, om.Config.MediaType)
	}
	if om.Config.Size > maxConfigSize {
		return fmt.Errorf("%s: package config is larger than %d MiB", ref, maxConfigSize>>20)
	}
	n := 0
	for _, l := range om.Layers {
		if l.MediaType == ContentMediaType {
			n++
			if l.Size > archive.MaxArchiveSize {
				return fmt.Errorf("%s: package archive is larger than %d MiB", ref, archive.MaxArchiveSize>>20)
			}
		}
	}
	if n != 1 {
		return fmt.Errorf("%s: a piri package has exactly one %s layer, found %d", ref, ContentMediaType, n)
	}
	return nil
}
