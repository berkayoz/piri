package manifest

import (
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
)

const valid = `apiVersion: piri.dev/v1alpha1
kind: Package
metadata:
  name: web
  version: 1.2.3
spec:
  piriVersion: ">=0.1.0"
  kube:
    versions: ">=1.34.0 <1.38.0"
`

func TestParseDefaults(t *testing.T) {
	m, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if m.Spec.Type != TypeApplication || m.Spec.Entrypoint != "main.star" {
		t.Errorf("defaults: %+v", m.Spec)
	}
	if err := m.CheckPiriVersion("0.1.0-dev"); err != nil {
		t.Errorf("dev build should satisfy >=0.1.0: %v", err)
	}
	if err := m.CheckPiriVersion("0.0.9"); err == nil {
		t.Error("0.0.9 should not satisfy >=0.1.0")
	}
	if err := m.CheckKubeVersion(semver.MustParse("1.34.0")); err != nil {
		t.Error(err)
	}
	if err := m.CheckKubeVersion(semver.MustParse("1.38.0")); err == nil {
		t.Error("1.38 should be out of range")
	}
}

func TestValidation(t *testing.T) {
	for mutate, want := range map[string]string{
		"name: web|name: Web_App":                                                           "DNS-1123 label",
		"version: 1.2.3|version: 1.2":                                                       "not a valid SemVer",
		"apiVersion: piri.dev/v1alpha1|apiVersion: v2":                                      "apiVersion must be",
		"spec:|spec:\n  type: libary":                                                       "spec.type must be",
		"spec:|spec:\n  colour: blue":                                                       "field colour not found",
		"spec:|spec:\n  type: library\n  entrypoint: x.star":                                "entrypoint is not allowed",
		"spec:|spec:\n  dependencies:\n    - name: k8s\n      ref: oci://x":                 "must be a Starlark identifier",
		"spec:|spec:\n  dependencies:\n    - name: a\n      ref: oci://x\n      path: ../a": "exactly one of ref, path, helm",
	} {
		parts := strings.SplitN(mutate, "|", 2)
		_, err := Parse([]byte(strings.Replace(valid, parts[0], parts[1], 1)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", parts[1], err, want)
		}
	}
}

func TestKubeVersionVendorSuffix(t *testing.T) {
	m := &Manifest{}
	m.Spec.Kube.Versions = ">=1.34.0 <1.38.0"
	for _, v := range []string{"1.34.2-gke.100", "1.35.4+k3s1", "1.34.0"} {
		if err := m.CheckKubeVersion(semver.MustParse(v)); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	if err := m.CheckKubeVersion(semver.MustParse("1.38.0-eks.1")); err == nil {
		t.Error("1.38.0-eks.1 should be out of range")
	}
}
