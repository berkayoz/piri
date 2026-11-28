// Package helmtest serves Helm charts for tests: a classic chart
// repository over HTTP, and charts pushed to an OCI registry with Helm's
// media types.
package helmtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/registry"
)

// Repo serves charts as a chart repository and returns its URL
// (http://127.0.0.1:port/charts).
func Repo(t testing.TB, charts ...*helmcompat.Chart) string {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	var idx strings.Builder
	idx.WriteString("apiVersion: v1\nentries:\n")
	byName := map[string][]*helmcompat.Chart{}
	var names []string
	for _, c := range charts {
		if byName[c.Name] == nil {
			names = append(names, c.Name)
		}
		byName[c.Name] = append(byName[c.Name], c)
	}
	for _, n := range names {
		fmt.Fprintf(&idx, "  %s:\n", n)
		for _, c := range byName[n] {
			file := fmt.Sprintf("%s-%s.tgz", c.Name, c.Version)
			data := c.Archive
			fmt.Fprintf(&idx, "  - {name: %s, version: %s, digest: %s, urls: [%s]}\n", c.Name, c.Version, strings.TrimPrefix(c.Digest, "sha256:"), file)
			mux.HandleFunc("/charts/"+file, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) })
		}
	}
	index := idx.String()
	mux.HandleFunc("/charts/index.yaml", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(index)) })
	return srv.URL + "/charts"
}

// PushOCI pushes a chart to repo/<chart name>:<version> as Helm does and
// returns the manifest digest.
func PushOCI(t testing.TB, client *registry.Client, repo string, c *helmcompat.Chart) string {
	t.Helper()
	cfg, err := json.Marshal(map[string]any{"apiVersion": "v2", "name": c.Name, "version": c.Version, "appVersion": c.AppVersion})
	if err != nil {
		t.Fatal(err)
	}
	cd := ocispec.Descriptor{MediaType: helmcompat.ConfigMediaType, Digest: digest.FromBytes(cfg), Size: int64(len(cfg))}
	ld := ocispec.Descriptor{MediaType: helmcompat.ChartLayerMediaType, Digest: digest.FromBytes(c.Archive), Size: int64(len(c.Archive))}
	om := ocispec.Manifest{MediaType: ocispec.MediaTypeImageManifest, Config: cd, Layers: []ocispec.Descriptor{ld}}
	om.SchemaVersion = 2
	raw, err := json.Marshal(om)
	if err != nil {
		t.Fatal(err)
	}
	r, err := registry.ParseRef(strings.TrimSuffix(repo, "/") + "/" + c.Name)
	if err != nil {
		t.Fatal(err)
	}
	tag := registry.TagForVersion(c.Version)
	md, err := client.PushManifest(context.Background(), r, ocispec.MediaTypeImageManifest, raw,
		map[digest.Digest][]byte{cd.Digest: cfg, ld.Digest: c.Archive}, []ocispec.Descriptor{cd, ld}, tag)
	if err != nil {
		t.Fatal(err)
	}
	return md.Digest.String()
}
