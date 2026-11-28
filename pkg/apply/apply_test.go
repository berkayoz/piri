package apply

import (
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"piri.dev/piri/pkg/release"
)

func e(kind, name string, eph bool) release.Entry {
	return release.Entry{Version: "v1", Kind: kind, Namespace: "ns", Name: name, Phase: "main", Ephemeral: eph}
}

func TestClusterInventory(t *testing.T) {
	revs := []*release.Revision{
		{Revision: 1, Status: release.StatusSuperseded, Inventory: []release.Entry{e("ConfigMap", "old", false)}},
		{Revision: 2, Status: release.StatusDeployed, Inventory: []release.Entry{e("ConfigMap", "a", false)}},
		{Revision: 3, Status: release.StatusFailed, Inventory: []release.Entry{e("ConfigMap", "a", false), e("ConfigMap", "b", false)}},
	}
	inv, dep := clusterInventory(revs)
	if dep.Revision != 2 || len(inv) != 2 || inv[1].Name != "b" {
		t.Fatalf("got %v (deployed %d)", inv, dep.Revision)
	}
	// After an uninstall with kept history, nothing earlier counts.
	revs = append(revs, &release.Revision{Revision: 4, Status: release.StatusUninstalled}, &release.Revision{Revision: 5, Status: release.StatusFailed, Inventory: []release.Entry{e("ConfigMap", "c", false)}})
	revs[1].Status = release.StatusSuperseded
	if inv, dep = clusterInventory(revs); dep != nil || len(inv) != 1 || inv[0].Name != "c" {
		t.Fatalf("after uninstall: %v %v", inv, dep)
	}
}

func TestRollbackTarget(t *testing.T) {
	revs := []*release.Revision{
		{Revision: 1, Status: release.StatusSuperseded},
		{Revision: 2, Status: release.StatusFailed},
		{Revision: 3, Status: release.StatusDeployed},
		{Revision: 4, Status: release.StatusFailed},
	}
	if r, err := rollbackTarget(revs, 0); err != nil || r.Revision != 1 {
		t.Fatalf("default target: %v %v", r, err)
	}
	if r, err := rollbackTarget(revs, 2); err != nil || r.Revision != 2 {
		t.Fatalf("named target: %v %v", r, err)
	}
	if _, err := rollbackTarget(revs, 9); err == nil {
		t.Fatal("want an error for a missing revision")
	}
	if _, err := rollbackTarget(revs[2:], 0); err == nil {
		t.Fatal("want an error without a previous deployed revision")
	}
}

func TestNewInventory(t *testing.T) {
	mk := func(kind, name, phase string) *Obj {
		u, _ := toUnstructured(map[string]any{"apiVersion": "v1", "kind": kind, "metadata": map[string]any{"name": name, "namespace": "ns"}})
		return &Obj{U: u, Phase: phase}
	}
	plan := &Plan{Phases: []*PhasePlan{
		{Info: release.PhaseInfo{Name: "main", Cleanup: "never"}, Runs: true, Items: []*Item{{Obj: mk("ConfigMap", "a", "main")}}},
		{Info: release.PhaseInfo{Name: "once", Cleanup: "never"}, Runs: false, Items: []*Item{{Obj: mk("ConfigMap", "kept", "once")}, {Obj: mk("ConfigMap", "never-applied", "once")}}},
		{Info: release.PhaseInfo{Name: "migrate", Cleanup: "before_next"}, Runs: true, Items: []*Item{{Obj: mk("Pod", "job", "migrate")}}},
	}}
	prev := []release.Entry{e("ConfigMap", "kept", false), e("Pod", "smoke", true)}
	var got []string
	for _, x := range newInventory(plan, nil, prev) {
		tag := ""
		if x.Ephemeral {
			tag = "*"
		}
		got = append(got, x.Name+tag)
	}
	if strings.Join(got, " ") != "a kept job* smoke*" {
		t.Fatalf("inventory: %v", got)
	}
}

func TestMaskSecrets(t *testing.T) {
	old := map[string]any{"data": map[string]any{"a": "x", "b": "y"}}
	cur := map[string]any{"data": map[string]any{"a": "x", "b": "z", "c": "new"}}
	maskSecrets(old, cur)
	o, c := old["data"].(map[string]any), cur["data"].(map[string]any)
	if o["a"] != "<masked>" || c["a"] != "<masked>" || c["b"] != "<masked, changed>" || c["c"] != "<masked>" {
		t.Fatalf("old %v new %v", o, c)
	}
}

func TestImmutableDetection(t *testing.T) {
	err := apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "x", nil)
	err.ErrStatus.Details.Causes = []metav1.StatusCause{{Field: "spec.selector", Message: `Invalid value: {}: field is immutable`}}
	if !isImmutable(err) || immutableFields(err)[0] != "spec.selector: Invalid value: {}: field is immutable" {
		t.Fatalf("immutable not detected: %v", immutableFields(err))
	}
	other := apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, "x", nil)
	other.ErrStatus.Details.Causes = []metav1.StatusCause{{Field: "data", Message: "Invalid value: too long"}}
	if isImmutable(other) {
		t.Fatal("a plain validation error isn't immutable")
	}
	it := &Item{Obj: &Obj{}}
	conflict := apierrors.NewApplyConflict([]metav1.StatusCause{{Type: metav1.CauseTypeFieldManagerConflict, Field: ".spec.replicas", Message: `conflict with "kube-controller-manager" using apps/v1`}}, "conflict")
	(&Config{}).classify(it, conflict)
	if len(it.Conflicts) != 1 || it.Conflicts[0].Manager != "kube-controller-manager" {
		t.Fatalf("conflict: %+v", it.Conflicts)
	}
	probs := (&Plan{Phases: []*PhasePlan{{Runs: true, Items: []*Item{{Obj: &Obj{U: mustU(t)}, Conflicts: it.Conflicts}}}}}).Problems(&Config{})
	if len(probs) != 1 || !strings.Contains(probs[0], "omit replicas") {
		t.Fatalf("problems: %v", probs)
	}
}

func mustU(t *testing.T) *unstructured.Unstructured {
	u, err := toUnstructured(map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "d", "namespace": "ns"}})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestPruneOrder(t *testing.T) {
	es := []release.Entry{
		{Version: "v1", Kind: "ConfigMap", Name: "c"},
		{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Name: "w"},
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "d"},
		{Version: "v1", Kind: "Namespace", Name: "n"},
	}
	var got []string
	for len(es) > 0 {
		best := 0
		for i := range es {
			if pruneLess(es[i], es[best]) {
				best = i
			}
		}
		got = append(got, es[best].Kind)
		es = append(es[:best], es[best+1:]...)
	}
	if strings.Join(got, " ") != "ValidatingWebhookConfiguration Deployment ConfigMap Namespace" {
		t.Fatalf("deletion order: %v", got)
	}
}

func TestFromRevisionRoundTrip(t *testing.T) {
	r := &release.Revision{
		Revision: 1,
		Phases:   []release.PhaseInfo{{Name: "main"}},
		Manifest: "---\n# Phase: main\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  annotations:\n    piri.dev/phase: main\n  name: a\n  namespace: ns\ndata:\n  n: \"1\"\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  annotations:\n    piri.dev/phase: main\n  name: d\nspec:\n  replicas: 3\n",
	}
	d, err := FromRevision(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Objects) != 2 || d.Objects[1].Wave() != 5 {
		t.Fatalf("objects: %v", d.Objects)
	}
	if n, _ := d.Objects[1].U.Object["spec"].(map[string]any)["replicas"].(int64); n != 3 {
		t.Fatalf("replicas should decode as int64, got %T", d.Objects[1].U.Object["spec"].(map[string]any)["replicas"])
	}
	r.Phases = nil
	if _, err := FromRevision(r); err == nil {
		t.Fatal("want an error for an object in an unknown phase")
	}
}

func TestGeneratedData(t *testing.T) {
	spec := map[string]genKey{"pw": {Length: 12, Charset: "hex"}, "kept": {Length: 8, Charset: "alnum"}}
	data, created, err := generatedData(spec, map[string]any{"kept": "a2VwdA=="}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(created, ",") != "pw" || data["kept"] != "a2VwdA==" || len(data["pw"].(string)) != 16 {
		t.Errorf("data %v, created %v", data, created)
	}
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/tls"}}
	if p := withGeneratedPlaceholders(u, []string{"tls.crt"}); p.Object["data"].(map[string]any)["tls.crt"] == nil || u.Object["data"] != nil {
		t.Error("placeholders go on a copy")
	}
}

func TestGenerateSpecFromChart(t *testing.T) {
	secret := func(spec string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": "s", "annotations": map[string]any{AnnotationGenerate: spec}},
		}}
	}
	spec, ok, err := generateSpec(secret(`{"tls.crt":{"from":"chart"},"pw":{"length":12,"charset":"hex"}}`))
	if err != nil || !ok || spec["tls.crt"].From != "chart" || spec["pw"].Length != 12 {
		t.Fatalf("spec %+v %v %v", spec, ok, err)
	}
	for _, bad := range []string{`{"k":{"from":"elsewhere"}}`, `{"k":{"from":"chart","length":3}}`, `{"k":{"charset":"alnum"}}`} {
		if _, _, err := generateSpec(secret(bad)); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	o := &Obj{U: secret(`{}`)}
	o.U.SetAnnotations(map[string]string{"piri.dev/weight": "-5"})
	if o.Weight() != -5 {
		t.Errorf("weight %d", o.Weight())
	}
}
