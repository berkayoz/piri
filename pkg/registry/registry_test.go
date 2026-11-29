package registry

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry/registrytest"
)

func TestParseRef(t *testing.T) {
	d := "sha256:" + strings.Repeat("a", 64)
	for in, want := range map[string]Ref{
		"oci://ghcr.io/acme/myapp":                 {Registry: "ghcr.io", Repository: "acme/myapp"},
		"oci://ghcr.io/acme/myapp:1.4.0":           {Registry: "ghcr.io", Repository: "acme/myapp", Tag: "1.4.0"},
		"oci://localhost:5000/myapp:1.0.0_build.1": {Registry: "localhost:5000", Repository: "myapp", Tag: "1.0.0_build.1"},
		"oci://localhost:5000/myapp@" + d:          {Registry: "localhost:5000", Repository: "myapp", Digest: d},
		"oci://ghcr.io/acme/myapp:1.4.0@" + d:      {Registry: "ghcr.io", Repository: "acme/myapp", Tag: "1.4.0", Digest: d},
	} {
		got, err := ParseRef(in)
		if err != nil || got != want {
			t.Errorf("ParseRef(%q) = %+v, %v", in, got, err)
			continue
		}
		if got.String() != in {
			t.Errorf("String() = %q, want %q", got.String(), in)
		}
	}
	for _, bad := range []string{"ghcr.io/acme/x", "oci://", "oci://ghcr.io/Acme/x", "oci://ghcr.io/x:bad+tag", "oci://ghcr.io/x@sha256:short"} {
		if _, err := ParseRef(bad); err == nil {
			t.Errorf("ParseRef(%q) accepted", bad)
		}
	}
	if v := VersionForTag("1.0.0_build.1"); v == nil || v.String() != "1.0.0+build.1" {
		t.Errorf("VersionForTag = %v", v)
	}
	if TagForVersion("1.0.0+b") != "1.0.0_b" {
		t.Error("TagForVersion")
	}
}

func newTestStore(t *testing.T, host string) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir(), Options{PlainHTTP: []string{host}, ConfigFile: filepath.Join(t.TempDir(), "config.json")})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testArtifact(t *testing.T, version, body string) *Artifact {
	t.Helper()
	dir := t.TempDir()
	man := "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: demo\n  version: " + version + "\n  license: MIT\n"
	os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte(man), 0o644)
	os.WriteFile(filepath.Join(dir, "main.star"), []byte(body), 0o644)
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer pkg.Close()
	a, err := archive.Build(pkg, archive.Options{})
	if err != nil {
		t.Fatal(err)
	}
	art, err := Build(Input{Archive: a, ManifestYAML: []byte(man), Schema: []byte("{}\n"), Readme: []byte("# demo\n"), Created: time.Unix(0, 0)})
	if err != nil {
		t.Fatal(err)
	}
	return art
}

func TestPushPullImmutable(t *testing.T) {
	ctx := context.Background()
	host := registrytest.Start(t)
	s := newTestStore(t, host)
	ref, _ := ParseRef("oci://" + host + "/acme/demo:1.0.0")

	a := testArtifact(t, "1.0.0", "def main(ctx):\n    return []\n")
	pinned, existed, err := s.Push(ctx, ref, a, false)
	if err != nil || existed {
		t.Fatalf("push: %v existed=%v", err, existed)
	}
	if pinned.Digest != a.Descriptor.Digest.String() {
		t.Fatalf("pinned %s, built %s", pinned.Digest, a.Descriptor.Digest)
	}
	// Same content again: a no-op.
	if _, existed, err := s.Push(ctx, ref, testArtifact(t, "1.0.0", "def main(ctx):\n    return []\n"), false); err != nil || !existed {
		t.Fatalf("re-push: %v existed=%v", err, existed)
	}
	// Different content under the same tag: refused, then forced.
	b := testArtifact(t, "1.0.0", "def main(ctx):\n    return [] # changed\n")
	if _, _, err := s.Push(ctx, ref, b, false); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("overwrite not refused: %v", err)
	}

	// Pull with a fresh cache.
	fresh := newTestStore(t, host)
	p, err := fresh.Pin(ctx, ref)
	if err != nil || p.Digest != pinned.Digest {
		t.Fatalf("pin: %v %v", p, err)
	}
	pkg, err := fresh.Package(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Manifest.Metadata.Name != "demo" || pkg.Layer(SchemaMediaType) == nil || pkg.OCI.Annotations["org.opencontainers.image.licenses"] != "MIT" {
		t.Fatalf("package = %+v", pkg)
	}
	files, data, err := fresh.Files(ctx, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if files.Digest != a.Content.Digest.String() || archive.Digest(data) != files.Digest {
		t.Fatal("content digest mismatch")
	}
	// Everything is cached now: no registry needed.
	offline := &Store{Cache: fresh.Cache}
	pkg2, err := offline.Package(ctx, p)
	if err != nil {
		t.Fatalf("offline: %v", err)
	}
	if _, _, err := offline.Files(ctx, pkg2); err != nil {
		t.Fatalf("offline files: %v", err)
	}

	if _, _, err := s.Push(ctx, ref, b, true); err != nil {
		t.Fatalf("forced push: %v", err)
	}
}

func TestResolveVersion(t *testing.T) {
	ctx := context.Background()
	host := registrytest.Start(t)
	s := newTestStore(t, host)
	repo, _ := ParseRef("oci://" + host + "/acme/demo")
	for _, v := range []string{"1.0.0", "1.2.0", "1.3.0-rc.1", "2.0.0"} {
		if _, _, err := s.Push(ctx, repo.WithTag(TagForVersion(v)), testArtifact(t, v, "x = 1\n"), false); err != nil {
			t.Fatal(err)
		}
	}
	for c, want := range map[string]string{"^1.0.0": "1.2.0", "~1.0": "1.0.0", ">=1.3.0-0 <2": "1.3.0-rc.1", "*": "2.0.0", "2.0.0": "2.0.0"} {
		r, v, err := s.ResolveVersion(ctx, repo, c)
		if err != nil || v != want || r.Tag != want || r.Digest == "" {
			t.Errorf("ResolveVersion(%q) = %v %q %v, want %s", c, r, v, err, want)
		}
	}
	if _, _, err := s.ResolveVersion(ctx, repo, "^3"); err == nil || !strings.Contains(err.Error(), "no version matches") {
		t.Errorf("no match: %v", err)
	}
}

func TestNotAPackage(t *testing.T) {
	ctx := context.Background()
	host := registrytest.Start(t)
	s := newTestStore(t, host)
	ref, _ := ParseRef("oci://" + host + "/acme/img:1")
	// Another kind of artifact: not a piri package.
	cfg := []byte("{}")
	d := content.NewDescriptorFromBytes("application/vnd.example.other.config.v1+json", cfg)
	man, _ := json.Marshal(ocispec.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageManifest, Config: d, Layers: []ocispec.Descriptor{}})
	if _, err := s.Client.PushManifest(ctx, ref, ocispec.MediaTypeImageManifest, man, map[digest.Digest][]byte{d.Digest: cfg}, []ocispec.Descriptor{d}, "1"); err != nil {
		t.Fatal(err)
	}
	p, err := s.Pin(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Package(ctx, p); err == nil || !strings.Contains(err.Error(), "is not a piri package (config media type application/vnd.example.other.config.v1+json)") {
		t.Fatalf("err = %v", err)
	}
}
