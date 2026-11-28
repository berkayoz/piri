// Package helmcompat bridges Helm charts into piri (docs/08): it loads chart
// archives, renders them with the Helm v4 template engine, turns the output
// into plain objects, and detects output that changes from one render to
// the next. The engine sits behind this package so it can be swapped
// (docs/12 open question 10).
//
// Rendering is pure: lookup always returns an empty result, DNS lookups are
// off, values schemas never load remote references, and Capabilities come
// from the kube profile.
package helmcompat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
)

// Media types of Helm charts in OCI registries.
const (
	ConfigMediaType     = "application/vnd.cncf.helm.config.v1+json"
	ChartLayerMediaType = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
	// LegacyChartLayerMediaType was used by Helm's experimental OCI support.
	LegacyChartLayerMediaType = "application/tar+gzip"
)

// MaxArchiveSize bounds a chart archive (compressed). Helm's loader bounds
// the decompressed size (100 MiB).
const MaxArchiveSize = 32 << 20

// Chart is a loaded Helm chart archive. It is immutable: every render loads
// a fresh copy from Archive, because Helm's dependency processing edits the
// chart in place.
type Chart struct {
	Name        string
	Version     string
	AppVersion  string
	Description string
	// KubeVersion is Chart.yaml's kubeVersion constraint ("" if none).
	KubeVersion string
	// Type is "application" or "library".
	Type string
	// Archive is the chart's .tgz.
	Archive []byte
	// Digest is the sha256 of Archive.
	Digest string
	// Values are the chart's values.yaml defaults.
	Values map[string]any
	// Schema is the chart's values.schema.json (nil if it has none).
	Schema []byte
	// CRDFiles are the files of crds/ directories (the chart's and every
	// subchart's), for types. Rendering decides which are installed.
	CRDFiles []File
	// Dependencies lists Chart.yaml's dependencies (name or alias).
	Dependencies []string
	// MissingDependencies lists declared dependencies whose charts aren't
	// in the archive (charts/ is incomplete).
	MissingDependencies []string
}

// File is a file of a chart.
type File struct {
	Name string // path within the chart, "crds/foo.yaml" or "charts/sub/crds/x.yaml"
	Data []byte
}

// IsLibrary reports whether the chart is a library chart.
func (c *Chart) IsLibrary() bool { return c.Type == "library" }

// Label is "name@version".
func (c *Chart) Label() string { return c.Name + "@" + c.Version }

// Load reads a chart archive (.tgz).
func Load(data []byte) (*Chart, error) {
	if len(data) > MaxArchiveSize {
		return nil, fmt.Errorf("Helm chart archive is larger than %d MiB", MaxArchiveSize>>20)
	}
	ch, err := loader.LoadArchive(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("loading Helm chart: %w", err)
	}
	if err := ch.Validate(); err != nil {
		return nil, fmt.Errorf("invalid Helm chart: %w", err)
	}
	md := ch.Metadata
	if _, err := semver.StrictNewVersion(strings.TrimPrefix(md.Version, "v")); err != nil {
		return nil, fmt.Errorf("Helm chart %s: version %q is not SemVer", md.Name, md.Version)
	}
	sum := sha256.Sum256(data)
	c := &Chart{
		Name: md.Name, Version: md.Version, AppVersion: md.AppVersion, Description: md.Description,
		KubeVersion: md.KubeVersion, Type: md.Type,
		Archive: data, Digest: "sha256:" + hex.EncodeToString(sum[:]),
		Values: ch.Values, Schema: ch.Schema,
	}
	if c.Type == "" {
		c.Type = "application"
	}
	var walk func(ch *chart.Chart, prefix string)
	walk = func(ch *chart.Chart, prefix string) {
		for _, f := range ch.Raw {
			if strings.HasPrefix(f.Name, "crds/") && isYAML(f.Name) {
				c.CRDFiles = append(c.CRDFiles, File{Name: path.Join(prefix, f.Name), Data: f.Data})
			}
		}
		for _, sub := range ch.Dependencies() {
			walk(sub, path.Join(prefix, "charts", sub.Name()))
		}
	}
	walk(ch, "")
	sort.Slice(c.CRDFiles, func(i, j int) bool { return c.CRDFiles[i].Name < c.CRDFiles[j].Name })
	have := map[string]bool{}
	for _, sub := range ch.Dependencies() {
		have[sub.Name()] = true
	}
	for _, d := range md.Dependencies {
		name := d.Name
		if d.Alias != "" {
			c.Dependencies = append(c.Dependencies, d.Alias)
		} else {
			c.Dependencies = append(c.Dependencies, name)
		}
		if !have[name] {
			c.MissingDependencies = append(c.MissingDependencies, name)
		}
	}
	return c, nil
}

func isYAML(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".json")
}

// load returns a fresh copy of the chart for one render.
func (c *Chart) load() (*chart.Chart, error) {
	return loader.LoadArchive(bytes.NewReader(c.Archive))
}
