package release

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
)

func newFake() dynamic.Interface {
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		secretGVR: "SecretList",
		leaseGVR:  "LeaseList",
	})
}

func rev(n int, st Status) *Revision {
	return &Revision{Name: "app", Namespace: "web", Revision: n, Status: st, Operation: OpUpgrade, Values: []byte(`{"a":1}`), StartedAt: time.Unix(int64(n), 0).UTC()}
}

func TestStoreRoundTripAndParts(t *testing.T) {
	ctx := context.Background()
	core := newFake()
	s := &Store{Client: core, Namespace: "web", PartSize: 1024}
	r := rev(1, StatusPendingInstall)
	noise := make([]byte, 4000)
	rand.Read(noise)
	r.Manifest = hex.EncodeToString(noise) // incompressible: several parts
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, r); err == nil {
		t.Fatal("creating a revision twice should fail")
	}
	l, _ := secrets(core, "web").List(ctx, metav1.ListOptions{})
	if len(l) < 4 {
		t.Fatalf("want the revision split into parts, got %d Secrets", len(l))
	}
	for _, sec := range l {
		if sec.Type != SecretType || sec.Labels[LabelRelease] != "app" || sec.Labels[LabelOwner] != "piri" {
			t.Fatalf("bad Secret %s: %v %v", sec.Name, sec.Type, sec.Labels)
		}
	}
	got, err := s.Get(ctx, "app", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Manifest != r.Manifest || got.Status != StatusPendingInstall {
		t.Fatal("round trip lost data")
	}
	// Shrinking removes the extra parts.
	r.Manifest, r.Status = "small", StatusDeployed
	if err := s.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	l, _ = secrets(core, "web").List(ctx, metav1.ListOptions{})
	if len(l) != 1 || l[0].Labels[LabelStatus] != "deployed" {
		t.Fatalf("want one Secret labeled deployed, got %d", len(l))
	}
	h, err := s.History(ctx, "app")
	if err != nil || len(h) != 1 || h[0].Manifest != "small" {
		t.Fatalf("history: %v %v", h, err)
	}
	if _, err := s.Get(ctx, "app", 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestTrimHistoryKeepsDeployed(t *testing.T) {
	ctx := context.Background()
	s := &Store{Client: newFake(), Namespace: "web"}
	// Revision 2 is the deployed one; 3-6 failed afterwards.
	for i, st := range []Status{StatusSuperseded, StatusDeployed, StatusFailed, StatusFailed, StatusFailed, StatusFailed} {
		if err := s.Create(ctx, rev(i+1, st)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.TrimHistory(ctx, "app", 2); err != nil {
		t.Fatal(err)
	}
	h, _ := s.History(ctx, "app")
	var got []int
	for _, r := range h {
		got = append(got, r.Revision)
	}
	if len(got) != 2 || got[0] != 2 || got[1] != 6 {
		t.Fatalf("want revisions [2 6], got %v", got)
	}
	sum, err := List(ctx, s.Client, "")
	if err != nil || len(sum) != 1 || sum[0].Revision != 6 || sum[0].Status != StatusFailed {
		t.Fatalf("list: %+v %v", sum, err)
	}
}

func TestLock(t *testing.T) {
	ctx := context.Background()
	core := newFake()
	a, err := Acquire(ctx, core, "web", "app", LockOptions{Holder: "a@h/1", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Acquire(ctx, core, "web", "app", LockOptions{Holder: "b@h/2", TTL: time.Minute})
	var le *LockedError
	if !errors.As(err, &le) || le.Holder != "a@h/1" {
		t.Fatalf("want LockedError held by a, got %v", err)
	}
	info, err := Inspect(ctx, core, "web", "app")
	if err != nil || info == nil || info.Holder != "a@h/1" || info.Expired {
		t.Fatalf("inspect: %+v %v", info, err)
	}
	if err := a.Unlock(ctx); err != nil {
		t.Fatal(err)
	}
	if info, _ := Inspect(ctx, core, "web", "app"); info != nil {
		t.Fatal("unlock should delete the Lease")
	}

	// An expired Lease is taken over.
	if _, err := Acquire(ctx, core, "web", "app", LockOptions{Holder: "dead@h/3", TTL: time.Second}); err != nil {
		t.Fatal(err)
	}
	l, _ := leases(core, "web").Get(ctx, LockName("app"))
	old := metav1.NewMicroTime(time.Now().Add(-time.Hour))
	l.Spec.RenewTime = &old
	if err := leases(core, "web").Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	b, err := Acquire(ctx, core, "web", "app", LockOptions{Holder: "b@h/2", TTL: time.Minute})
	if err != nil {
		t.Fatalf("taking over an expired lock: %v", err)
	}
	defer b.Unlock(ctx)
	if err := BreakLock(ctx, core, "web", "app"); err != nil {
		t.Fatal(err)
	}
}

func TestParseFile(t *testing.T) {
	f, err := ParseFile([]byte(`apiVersion: piri.dev/v1alpha1
kind: Release
metadata: {name: myapp, namespace: web}
spec:
  package: ./myapp
  valuesFiles: [prod.yaml]
  values:
    z: 1
    a: {b: 2}
  apply: {timeout: 10m, atomic: true, prune: false}
  history: {max: 3}
`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Spec.Apply.Timeout.Duration != 10*time.Minute || !*f.Spec.Apply.Atomic || *f.Spec.Apply.Prune || f.Spec.History.Max != 3 {
		t.Fatalf("bad apply spec: %+v", f.Spec)
	}
	v, err := f.ValuesLayer()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := v.MarshalOrderedJSON()
	if string(b) != `{"z":1,"a":{"b":2}}` {
		t.Fatalf("values: %s", b)
	}
	for _, bad := range []string{
		"apiVersion: piri.dev/v1alpha1\nkind: Release\nmetadata: {name: x}\nspec: {}\n",
		"apiVersion: piri.dev/v1alpha1\nkind: Release\nmetadata: {name: Bad_Name}\nspec: {package: x}\n",
		"apiVersion: piri.dev/v1alpha1\nkind: Release\nmetadata: {name: x}\nspec: {package: x, unknown: 1}\n",
		"apiVersion: piri.dev/v1alpha1\nkind: Release\nmetadata: {name: x}\nspec: {package: x, apply: {timeout: soon}}\n",
	} {
		if _, err := ParseFile([]byte(bad)); err == nil {
			t.Errorf("want an error for %q", bad)
		}
	}
}
