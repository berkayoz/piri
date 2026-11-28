package lock

import (
	"strings"
	"testing"

	"piri.dev/piri/pkg/manifest"
)

func TestRoundTrip(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	f := &File{LockVersion: 1, ManifestDigest: d, Packages: map[string]*Entry{
		"redis":        {Ref: "oci://ghcr.io/x/redis", Version: "18.2.3", Digest: d},
		"redis/common": {Ref: "oci://ghcr.io/x/common", Version: "1.1.4", Digest: d},
	}}
	data, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g, err := Parse(data)
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	if g.Packages["redis/common"].Version != "1.1.4" {
		t.Fatalf("%+v", g)
	}
	again, _ := g.Marshal()
	if string(again) != string(data) {
		t.Fatal("not canonical")
	}
	for _, bad := range []string{
		"lockVersion: 2\nmanifestDigest: " + d + "\n",
		"lockVersion: 1\nmanifestDigest: x\n",
		"lockVersion: 1\nmanifestDigest: " + d + "\npackages:\n  a: {version: 1.0.0, digest: " + d + "}\n",
		"lockVersion: 1\nmanifestDigest: " + d + "\npackages:\n  a: {ref: oci://x/y, version: 1.0.0, digest: sha256:12}\n",
		"lockVersion: 1\nmanifestDigest: " + d + "\nextra: 1\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestManifestDigest(t *testing.T) {
	a := Section{Path: "", Deps: []manifest.Dependency{{Name: "redis", Ref: "oci://x/redis", Version: "^1"}}}
	b := Section{Path: "lib", Deps: nil}
	if ManifestDigest([]Section{a, b}) != ManifestDigest([]Section{b, a}) {
		t.Fatal("order-dependent")
	}
	a2 := a
	a2.Deps = []manifest.Dependency{{Name: "redis", Ref: "oci://x/redis", Version: "^2"}}
	if ManifestDigest([]Section{a, b}) == ManifestDigest([]Section{a2, b}) {
		t.Fatal("constraint change not detected")
	}
}
