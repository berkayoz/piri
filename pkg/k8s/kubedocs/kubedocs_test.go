package kubedocs

import (
	"strings"
	"testing"

	"piri.dev/piri/pkg/k8s/kubedata"
)

// Every bundled type minor has docs, and they describe the same types.
func TestDocsMatchTypes(t *testing.T) {
	for _, minor := range kubedata.Available() {
		tb, err := kubedata.Load(minor)
		if err != nil {
			t.Fatal(err)
		}
		db, err := Load(minor)
		if err != nil {
			t.Fatal(err)
		}
		if db.KubeVersion != tb.KubeVersion {
			t.Errorf("%s: docs are for %s, types for %s", minor, db.KubeVersion, tb.KubeVersion)
		}
		for name := range db.Types {
			if tb.Types[name] == nil {
				t.Errorf("%s: docs for unknown type %s", minor, name)
			}
		}
		dep := db.Types["io.k8s.api.apps.v1.Deployment"]
		if dep == nil || !strings.Contains(dep.Doc, "Deployment") {
			t.Fatalf("%s: no Deployment docs", minor)
		}
		if d := db.Types["io.k8s.api.core.v1.Container"].Field("imagePullPolicy"); d == nil || !strings.Contains(d.Doc, "Always") {
			t.Errorf("%s: Container.imagePullPolicy docs = %+v", minor, d)
		}
	}
}
