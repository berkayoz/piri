//go:build e2e

// Package e2e is the M3 exit-criterion suite (docs/12): install, upgrade,
// rollback and uninstall against a real cluster, with failure injection
// (a process killed mid-apply, a webhook that is down, an immutable field
// change). It drives the piri binary like a user would.
//
//	go test -tags e2e ./test/e2e            # current kubeconfig context
//	hack/e2e-kind.sh                        # every bundled minor on kind
package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

var piri string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "piri-e2e")
	if err != nil {
		panic(err)
	}
	piri = filepath.Join(dir, "piri")
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..")
	b := exec.Command("go", "build", "-o", piri, "./cmd/piri")
	b.Dir = root
	b.Stdout, b.Stderr = os.Stderr, os.Stderr
	if err := b.Run(); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	out, err string
	code     int
}

func (r result) all() string { return r.out + r.err }

func run(t *testing.T, args ...string) result {
	t.Helper()
	cmd := exec.Command(piri, args...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	cmd.Stdin = strings.NewReader("")
	err := cmd.Run()
	r := result{out: o.String(), err: e.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		r.code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("piri %v: %v", args, err)
	}
	return r
}

// ok runs piri and fails the test unless it exits 0.
func ok(t *testing.T, args ...string) result {
	t.Helper()
	r := run(t, args...)
	if r.code != 0 {
		t.Fatalf("piri %s: exit %d\n%s", strings.Join(args, " "), r.code, r.all())
	}
	return r
}

// fails runs piri and expects an exit code and output containing want.
func fails(t *testing.T, code int, want string, args ...string) result {
	t.Helper()
	r := run(t, args...)
	if r.code != code {
		t.Fatalf("piri %s: want exit %d, got %d\n%s", strings.Join(args, " "), code, r.code, r.all())
	}
	if !strings.Contains(r.all(), want) {
		t.Fatalf("piri %s: output doesn't contain %q:\n%s", strings.Join(args, " "), want, r.all())
	}
	return r
}

func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func kubectlIn(t *testing.T, stdin string, args ...string) {
	t.Helper()
	cmd := exec.Command("kubectl", args...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("kubectl %v: %v\n%s", args, err, out)
	}
}

func exists(ns, kind, name string) bool {
	return exec.Command("kubectl", "-n", ns, "get", kind, name).Run() == nil
}

// namespace returns a fresh namespace, deleted after the test.
func namespace(t *testing.T, name string) string {
	ns := "e2e-" + name
	exec.Command("kubectl", "delete", "ns", ns, "--wait=true", "--timeout=120s").Run()
	t.Cleanup(func() {
		if os.Getenv("E2E_KEEP") == "" {
			exec.Command("kubectl", "delete", "ns", ns, "--wait=false").Run()
		}
	})
	return ns
}

func testdata(name string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata", name)
}

// history returns "rev:status:operation" lines.
func history(t *testing.T, ns, rel string) []string {
	t.Helper()
	r := ok(t, "history", rel, "-n", ns, "-o", "json")
	var out []string
	// Minimal parsing keeps the suite free of piri's packages.
	for _, l := range strings.Split(r.out, "\n") {
		l = strings.TrimSpace(strings.TrimSuffix(l, ","))
		switch {
		case strings.HasPrefix(l, `"revision":`):
			out = append(out, strings.TrimPrefix(l, `"revision": `))
		case strings.HasPrefix(l, `"status":`):
			out[len(out)-1] += ":" + strings.Trim(strings.TrimPrefix(l, `"status": `), `"`)
		case strings.HasPrefix(l, `"operation":`):
			out[len(out)-1] += ":" + strings.Trim(strings.TrimPrefix(l, `"operation": `), `"`)
		}
	}
	return out
}

func wantHistory(t *testing.T, ns, rel string, want ...string) {
	t.Helper()
	got := history(t, ns, rel)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("history of %s: got %v, want %v", rel, got, want)
	}
}

const app = "e2e-app" // fullname of release "app" is "app-e2e-app"

func TestLifecycle(t *testing.T) {
	ns := namespace(t, "lifecycle")
	pkg := testdata("app")
	ok(t, "apply", "app", pkg, "-n", ns, "--create-namespace", "--yes")
	wantHistory(t, ns, "app", "1:deployed:install")
	token := kubectl(t, "-n", ns, "get", "secret", "app-e2e-app-generated", "-o", "jsonpath={.data.token}")
	if len(token) < 24 {
		t.Fatalf("generated token missing: %q", token)
	}
	migrateUID := kubectl(t, "-n", ns, "get", "job", "app-e2e-app-migrate", "-o", "jsonpath={.metadata.uid}")

	// diff --exit-code: 0 when up to date, 2 with changes.
	ok(t, "diff", "app", pkg, "-n", ns, "--exit-code")
	fails(t, 2, "~ ConfigMap", "diff", "app", pkg, "-n", ns, "--set", "message=bye", "--set", "extra=false", "--exit-code")

	// Upgrade: an update and a prune; the generated key survives.
	r := ok(t, "apply", "app", pkg, "-n", ns, "--set", "message=bye", "--set", "extra=false", "--yes")
	if !strings.Contains(r.all(), "prune: deleted ConfigMap "+ns+"/app-e2e-app-extra") {
		t.Fatalf("extra ConfigMap not pruned:\n%s", r.all())
	}
	if exists(ns, "configmap", "app-e2e-app-extra") {
		t.Fatal("extra ConfigMap still exists")
	}
	if got := kubectl(t, "-n", ns, "get", "cm", "app-e2e-app", "-o", "jsonpath={.data.message}"); got != "bye" {
		t.Fatalf("message = %q", got)
	}
	if got := kubectl(t, "-n", ns, "get", "secret", "app-e2e-app-generated", "-o", "jsonpath={.data.token}"); got != token {
		t.Fatal("upgrade regenerated the token")
	}
	if kubectl(t, "-n", ns, "get", "job", "app-e2e-app-migrate", "-o", "jsonpath={.metadata.uid}") == migrateUID {
		t.Fatal("migrate job wasn't recreated on upgrade")
	}
	migrateUID = kubectl(t, "-n", ns, "get", "job", "app-e2e-app-migrate", "-o", "jsonpath={.metadata.uid}")

	// The same apply again is a no-op: no revision, no phases.
	if r := ok(t, "apply", "app", pkg, "-n", ns, "--set", "message=bye", "--set", "extra=false", "--yes"); !strings.Contains(r.all(), "no changes") {
		t.Fatalf("want a no-op:\n%s", r.all())
	}
	wantHistory(t, ns, "app", "1:superseded:install", "2:deployed:upgrade")

	// Rollback to 1: from the stored manifest, migrate doesn't run.
	ok(t, "rollback", "app", "1", "-n", ns, "--yes")
	wantHistory(t, ns, "app", "1:superseded:install", "2:superseded:upgrade", "3:deployed:rollback")
	if !exists(ns, "configmap", "app-e2e-app-extra") {
		t.Fatal("rollback didn't restore the extra ConfigMap")
	}
	if got := kubectl(t, "-n", ns, "get", "cm", "app-e2e-app", "-o", "jsonpath={.data.message}"); got != "hello" {
		t.Fatalf("message after rollback = %q", got)
	}
	if kubectl(t, "-n", ns, "get", "job", "app-e2e-app-migrate", "-o", "jsonpath={.metadata.uid}") != migrateUID {
		t.Fatal("migrate (when = install, upgrade) ran on rollback")
	}
	// Default rollback target: the previous deployed revision (2).
	ok(t, "rollback", "app", "-n", ns, "--yes")
	if got := kubectl(t, "-n", ns, "get", "cm", "app-e2e-app", "-o", "jsonpath={.data.message}"); got != "bye" {
		t.Fatalf("message after second rollback = %q", got)
	}

	// Drift: an edit shows up in status --drift.
	kubectl(t, "-n", ns, "patch", "cm", "app-e2e-app", "--type", "merge", "-p", `{"data":{"message":"edited"}}`)
	if r := ok(t, "status", "app", "-n", ns, "--drift"); !strings.Contains(r.out, "-  message: edited") {
		t.Fatalf("drift not reported:\n%s", r.out)
	}

	// get: values are redacted, the manifest masks Secret data.
	ok(t, "apply", "app", pkg, "-n", ns, "--set", "password=topsecret1", "--yes", "--force-conflicts")
	if r := ok(t, "get", "values", "app", "-n", ns); strings.Contains(r.out, "topsecret1") || !strings.Contains(r.out, "<redacted>") {
		t.Fatalf("get values leaks a sensitive value:\n%s", r.out)
	}
	if r := ok(t, "get", "manifest", "app", "-n", ns); strings.Contains(r.out, "topsecret1") {
		t.Fatalf("get manifest leaks a sensitive value:\n%s", r.out)
	}
	if r := ok(t, "get", "values", "app", "-n", ns, "--show-sensitive"); !strings.Contains(r.out, "topsecret1") {
		t.Fatalf("--show-sensitive:\n%s", r.out)
	}
	if r := ok(t, "list", "-n", ns); !strings.Contains(r.out, "app") || !strings.Contains(r.out, "deployed") {
		t.Fatalf("list:\n%s", r.out)
	}

	// Uninstall --keep-history: the uninstall phase runs, objects go.
	r = ok(t, "uninstall", "app", "-n", ns, "--keep-history")
	if !strings.Contains(r.all(), "phase goodbye  [1/1 complete]") {
		t.Fatalf("uninstall phase didn't run:\n%s", r.all())
	}
	for _, o := range []string{"deployment/app-e2e-app", "configmap/app-e2e-app", "secret/app-e2e-app-generated", "job/app-e2e-app-migrate", "job/app-e2e-app-goodbye"} {
		kind, name, _ := strings.Cut(o, "/")
		if exists(ns, kind, name) {
			t.Fatalf("%s still exists after uninstall", o)
		}
	}
	h := history(t, ns, "app")
	if !strings.Contains(h[len(h)-1], ":uninstalled:") {
		t.Fatalf("history after uninstall --keep-history: %v", h)
	}
	// A new apply installs again; a plain uninstall removes the history.
	ok(t, "apply", "app", pkg, "-n", ns, "--yes")
	h = history(t, ns, "app")
	if !strings.HasSuffix(h[len(h)-1], ":deployed:install") {
		t.Fatalf("reinstall: %v", h)
	}
	ok(t, "uninstall", "app", "-n", ns)
	fails(t, 1, "not found", "history", "app", "-n", ns)
}

// TestKilledMidApply: a piri process killed during an apply leaves its
// revision pending and its lock behind. Others are refused (exit 4) until
// the lock expires or is broken; the next operation marks the revision
// failed and continues.
func TestKilledMidApply(t *testing.T) {
	ns := namespace(t, "killed")
	pkg := testdata("app")
	kill := func() {
		t.Helper()
		cmd := exec.Command(piri, "apply", "app", pkg, "-n", ns, "--create-namespace", "--yes", "--set", "migrate.sleep=120", "--lock-ttl", "8s")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(90 * time.Second)
		for {
			o, _ := exec.Command("kubectl", "-n", ns, "get", "job", "app-e2e-app-migrate", "-o", "jsonpath={.status.active}").Output()
			if string(o) == "1" {
				break
			}
			if time.Now().After(deadline) {
				cmd.Process.Kill()
				t.Fatalf("apply didn't reach the migrate phase:\n%s", out.String())
			}
			time.Sleep(time.Second)
		}
		cmd.Process.Signal(syscall.SIGKILL)
		cmd.Wait()
	}

	kill()
	h := history(t, ns, "app")
	if len(h) != 1 || !strings.Contains(h[0], "pending-install") {
		t.Fatalf("want a pending-install revision, got %v", h)
	}
	fails(t, 4, "is locked by", "apply", "app", pkg, "-n", ns, "--yes")
	time.Sleep(9 * time.Second) // the lock expires
	r := ok(t, "apply", "app", pkg, "-n", ns, "--yes")
	if !strings.Contains(r.all(), "interrupted operation; marking it failed") {
		t.Fatalf("stale revision not recovered:\n%s", r.all())
	}
	wantHistory(t, ns, "app", "1:failed:install", "2:deployed:install")

	// Killed again during an upgrade, then piri unlock breaks the lock.
	kill2 := exec.Command(piri, "apply", "app", pkg, "-n", ns, "--yes", "--set", "migrate.sleep=120", "--set", "message=two")
	if err := kill2.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 90; i++ {
		if strings.Contains(strings.Join(history(t, ns, "app"), " "), "pending-upgrade") {
			if o, _ := exec.Command("kubectl", "-n", ns, "get", "job", "app-e2e-app-migrate", "-o", "jsonpath={.status.active}").Output(); string(o) == "1" {
				break
			}
		}
		time.Sleep(time.Second)
	}
	kill2.Process.Signal(syscall.SIGKILL)
	kill2.Wait()
	if r := ok(t, "status", "app", "-n", ns); !strings.Contains(r.out, "Lock:      held") {
		t.Fatalf("status doesn't show the lock:\n%s", r.out)
	}
	ok(t, "unlock", "app", "-n", ns, "--yes")
	ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--set", "message=two")
	wantHistory(t, ns, "app", "1:failed:install", "2:superseded:install", "3:failed:upgrade", "4:deployed:upgrade")
	if got := kubectl(t, "-n", ns, "get", "cm", "app-e2e-app", "-o", "jsonpath={.data.message}"); got != "two" {
		t.Fatalf("message = %q", got)
	}
	ok(t, "uninstall", "app", "-n", ns)
}

func webhook(name, ns, resource string, ops ...string) string {
	return fmt.Sprintf(`apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: %s
webhooks:
  - name: down.e2e.piri.dev
    admissionReviewVersions: [v1]
    sideEffects: None
    failurePolicy: Fail
    timeoutSeconds: 2
    clientConfig:
      service: {namespace: %s, name: no-such-webhook, port: 443}
    namespaceSelector:
      matchLabels: {kubernetes.io/metadata.name: %s}
    rules:
      - apiGroups: ["*"]
        apiVersions: ["*"]
        operations: [%s]
        resources: [%s]
`, name, ns, ns, strings.Join(ops, ", "), resource)
}

// TestWebhookDown: a webhook whose backend is down rejects requests. When
// the plan's dry-run hits it, nothing changes; when it hits mid-apply, the
// revision fails and --atomic rolls back.
func TestWebhookDown(t *testing.T) {
	ns := namespace(t, "webhook")
	pkg := testdata("app")
	ok(t, "apply", "app", pkg, "-n", ns, "--create-namespace", "--yes")

	// Down for ConfigMap updates: the server dry-run fails, nothing is recorded.
	wh := "e2e-down-" + ns
	kubectlIn(t, webhook(wh, ns, "configmaps", "UPDATE"), "apply", "-f", "-")
	t.Cleanup(func() {
		exec.Command("kubectl", "delete", "validatingwebhookconfiguration", wh, "--ignore-not-found").Run()
	})
	time.Sleep(2 * time.Second)
	fails(t, 1, "server dry-run", "apply", "app", pkg, "-n", ns, "--yes", "--set", "message=two")
	wantHistory(t, ns, "app", "1:deployed:install")

	// Down for Job creation: the migrate phase fails mid-apply; --atomic
	// rolls back (rollback doesn't run migrate, so it succeeds).
	kubectlIn(t, webhook(wh, ns, "jobs", "CREATE"), "apply", "-f", "-")
	time.Sleep(2 * time.Second)
	r := fails(t, 1, "phase migrate", "apply", "app", pkg, "-n", ns, "--yes", "--set", "extra=false", "--atomic")
	if !strings.Contains(r.all(), "atomic: rolling back to revision 1") {
		t.Fatalf("no atomic rollback:\n%s", r.all())
	}
	wantHistory(t, ns, "app", "1:superseded:install", "2:failed:upgrade", "3:deployed:rollback")
	if !exists(ns, "configmap", "app-e2e-app-extra") {
		t.Fatal("a failed upgrade must not prune")
	}

	// Webhook back to normal: the upgrade goes through.
	kubectl(t, "delete", "validatingwebhookconfiguration", wh)
	time.Sleep(2 * time.Second)
	ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--set", "extra=false")
	if exists(ns, "configmap", "app-e2e-app-extra") {
		t.Fatal("extra ConfigMap not pruned")
	}
	ok(t, "uninstall", "app", "-n", ns)
}

// TestImmutable: changing an immutable field fails in the plan with the
// field named; --replace-immutable deletes and recreates the object.
func TestImmutable(t *testing.T) {
	ns := namespace(t, "immutable")
	pkg := testdata("app")
	ok(t, "apply", "app", pkg, "-n", ns, "--create-namespace", "--yes")
	uid := kubectl(t, "-n", ns, "get", "deploy", "app-e2e-app", "-o", "jsonpath={.metadata.uid}")
	fails(t, 1, "spec.selector", "apply", "app", pkg, "-n", ns, "--yes", "--set", "selector=b")
	wantHistory(t, ns, "app", "1:deployed:install")
	r := ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--set", "selector=b", "--replace-immutable")
	if !strings.Contains(r.all(), "replacing apps/Deployment") {
		t.Fatalf("no replacement:\n%s", r.all())
	}
	if kubectl(t, "-n", ns, "get", "deploy", "app-e2e-app", "-o", "jsonpath={.metadata.uid}") == uid {
		t.Fatal("Deployment wasn't recreated")
	}
	if got := kubectl(t, "-n", ns, "get", "deploy", "app-e2e-app", "-o", "jsonpath={.spec.selector.matchLabels.sel}"); got != "b" {
		t.Fatalf("selector = %q", got)
	}
	ok(t, "uninstall", "app", "-n", ns)
}

// TestAdoptAndConflicts: existing objects need --adopt; fields owned by
// another manager need --force-conflicts, with a hint for replicas.
func TestAdoptAndConflicts(t *testing.T) {
	ns := namespace(t, "adopt")
	pkg := testdata("app")
	kubectl(t, "create", "namespace", ns)
	kubectl(t, "-n", ns, "create", "configmap", "app-e2e-app", "--from-literal=message=mine")
	fails(t, 1, "--adopt", "apply", "app", pkg, "-n", ns, "--yes")
	ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--adopt")
	if got := kubectl(t, "-n", ns, "get", "cm", "app-e2e-app", "-o", "jsonpath={.metadata.labels.piri\\.dev/release}"); got != "app" {
		t.Fatalf("adopted ConfigMap not labeled: %q", got)
	}
	if got := kubectl(t, "-n", ns, "get", "cm", "app-e2e-app", "-o", "jsonpath={.data.message}"); got != "hello" {
		t.Fatalf("adopted ConfigMap message = %q", got)
	}

	// Another manager (an autoscaler, here kubectl) owns spec.replicas.
	kubectl(t, "-n", ns, "patch", "deploy", "app-e2e-app", "--type", "merge", "-p", `{"spec":{"replicas":2}}`)
	fails(t, 1, "the package should omit replicas", "apply", "app", pkg, "-n", ns, "--yes", "--set", "replicas=3")
	ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--set", "replicas=3", "--force-conflicts")
	if got := kubectl(t, "-n", ns, "get", "deploy", "app-e2e-app", "-o", "jsonpath={.spec.replicas}"); got != "3" {
		t.Fatalf("replicas = %q", got)
	}
	// piri.dev/prune: "false" keeps an object that is no longer rendered.
	ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--set", "replicas=3", "--set", "keepExtra=true")
	ok(t, "apply", "app", pkg, "-n", ns, "--yes", "--set", "replicas=3", "--set", "extra=false")
	if !exists(ns, "configmap", "app-e2e-app-extra") {
		t.Fatal("piri.dev/prune: false object was pruned")
	}
	// A kept object leaves the inventory, so uninstall leaves it alone too.
	ok(t, "uninstall", "app", "-n", ns)
	if !exists(ns, "configmap", "app-e2e-app-extra") {
		t.Fatal("uninstall deleted an object pruning had kept")
	}
}

// TestCRDs: a CRD and its objects in one apply (crds phase, establishment
// wait, no server dry-run for the not yet served kind); uninstall keeps
// the CRD unless --keep-crds=false.
func TestCRDs(t *testing.T) {
	ns := namespace(t, "crds")
	pkg := testdata("crds")
	exec.Command("kubectl", "delete", "crd", "widgets.e2e.piri.dev", "--ignore-not-found").Run()
	t.Cleanup(func() { exec.Command("kubectl", "delete", "crd", "widgets.e2e.piri.dev", "--ignore-not-found").Run() })
	r := ok(t, "apply", "w", pkg, "-n", ns, "--create-namespace", "--yes")
	if !strings.Contains(r.all(), "its CRD is installed by this release") {
		t.Fatalf("plan note missing:\n%s", r.all())
	}
	if got := kubectl(t, "-n", ns, "get", "widget", "w", "-o", "jsonpath={.spec.size}"); got != "1" {
		t.Fatalf("widget size = %q", got)
	}
	ok(t, "apply", "w", pkg, "-n", ns, "--yes", "--set", "size=2")
	ok(t, "uninstall", "w", "-n", ns)
	if !exists("", "crd", "widgets.e2e.piri.dev") {
		t.Fatal("uninstall deleted the CRD")
	}
	ok(t, "apply", "w", pkg, "-n", ns, "--yes")
	ok(t, "uninstall", "w", "-n", ns, "--keep-crds=false")
	if exists("", "crd", "widgets.e2e.piri.dev") {
		t.Fatal("--keep-crds=false kept the CRD")
	}
}

// TestReleaseFile: a Release file with values, transforms (including a
// strategic merge patch) and policy;
// flags override it; rollback --rerender re-renders the stored inputs.
func TestReleaseFile(t *testing.T) {
	ns := namespace(t, "file")
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("prod.yaml", "message: from-file\n")
	write("sidecar.star", `def transform(objs, ctx, args):
    for o in objs:
        if o.kind == "ConfigMap":
            o.data["transformed"] = args.mark
    return objs
`)
	write("release.yaml", fmt.Sprintf(`apiVersion: piri.dev/v1alpha1
kind: Release
metadata: {name: rf, namespace: %s}
spec:
  package: %s
  valuesFiles: [prod.yaml]
  values:
    replicas: 2
  transforms:
    - labels: {team: payments}
      target: {}
    - starlark:
        file: sidecar.star
        args: {mark: "yes"}
    - drop:
        target: {kind: Secret, name: "*-static"}
    - patch:
        target: {kind: Deployment}
        merge:
          spec:
            template:
              spec:
                containers:
                  - name: pause
                    env: [{name: TIER, value: web}]
  policy:
    rules:
      PIRI004: "off"
  apply:
    timeout: 3m
  history:
    max: 2
`, ns, testdata("app")))
	rf := filepath.Join(dir, "release.yaml")
	r := ok(t, "apply", "-f", rf, "--create-namespace", "--yes")
	if strings.Contains(r.all(), "PIRI004") {
		t.Fatalf("spec.policy not applied:\n%s", r.all())
	}
	if got := kubectl(t, "-n", ns, "get", "cm", "rf-e2e-app", "-o", "jsonpath={.data.message}/{.data.transformed}/{.metadata.labels.team}"); got != "from-file/yes/payments" {
		t.Fatalf("ConfigMap = %q", got)
	}
	if exists(ns, "secret", "rf-e2e-app-static") {
		t.Fatal("drop transform ignored")
	}
	if got := kubectl(t, "-n", ns, "get", "deploy", "rf-e2e-app", "-o", "jsonpath={.spec.replicas}"); got != "2" {
		t.Fatalf("replicas = %q", got)
	}
	// The strategic merge patch merges containers by name (patch metadata
	// from the type bundle), keeping the image.
	if got := kubectl(t, "-n", ns, "get", "deploy", "rf-e2e-app", "-o", "jsonpath={.spec.template.spec.containers[*].name}/{.spec.template.spec.containers[0].image}/{.spec.template.spec.containers[0].env[0].value}"); !strings.HasPrefix(got, "pause/") || !strings.HasSuffix(got, "/web") || strings.Count(got, "/") < 2 {
		t.Fatalf("containers after the merge patch = %q", got)
	}
	if r := ok(t, "get", "transforms", "rf", "-n", ns); !strings.Contains(r.out, "args.mark") {
		t.Fatalf("stored transforms don't embed the Starlark source:\n%s", r.out)
	}
	// Flags override the file; -f values come after the file's values.
	write("override.yaml", "message: from-flag\n")
	ok(t, "apply", "-f", rf, "-f", filepath.Join(dir, "override.yaml"), "--yes")
	if got := kubectl(t, "-n", ns, "get", "cm", "rf-e2e-app", "-o", "jsonpath={.data.message}"); got != "from-flag" {
		t.Fatalf("message = %q", got)
	}
	// The transform file can change or vanish: --rerender uses the stored copy.
	os.Remove(filepath.Join(dir, "sidecar.star"))
	ok(t, "rollback", "rf", "1", "-n", ns, "--yes", "--rerender")
	if got := kubectl(t, "-n", ns, "get", "cm", "rf-e2e-app", "-o", "jsonpath={.data.message}/{.data.transformed}"); got != "from-file/yes" {
		t.Fatalf("after rerender rollback: %q", got)
	}
	if h := history(t, ns, "rf"); len(h) != 2 {
		t.Fatalf("history.max: 2 not applied: %v", h)
	}
	ok(t, "uninstall", "rf", "-n", ns)
}

// TestKubeProfileDump: the dumped profile renders like apply does.
func TestKubeProfileDump(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "profile.yaml")
	ok(t, "kube-profile", "dump", "-o", f)
	b, _ := os.ReadFile(f)
	if !strings.Contains(string(b), "kind: KubeProfile") || !strings.Contains(string(b), "kind: Deployment") {
		t.Fatalf("profile:\n%.400s", b)
	}
	ok(t, "render", testdata("app"), "--profile", f)
}

// TestGeneratedTypedSecret: generated keys a Secret's type requires
// (kubernetes.io/tls) are created before the rest of the Secret, so the
// API server accepts it; later applies keep the values.
func TestGeneratedTypedSecret(t *testing.T) {
	ns := namespace(t, "gentls")
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte("apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: gentls\n  version: 1.0.0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "main.star"), []byte(`def main(ctx):
    return [{
        "apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/tls",
        "metadata": {"name": "tls", "annotations": {"piri.dev/generate": json.encode({
            "tls.crt": {"length": 32, "charset": "alnum"},
            "tls.key": {"length": 32, "charset": "alnum"},
        })}},
    }]
`), 0o644)
	kubectl(t, "create", "ns", ns)
	// The server dry-run of a new typed Secret needs its generated keys.
	ok(t, "diff", "g", dir, "-n", ns)
	ok(t, "apply", "g", dir, "-n", ns, "--yes")
	crt := kubectl(t, "-n", ns, "get", "secret", "tls", "-o", "jsonpath={.data.tls\\.crt}")
	if crt == "" {
		t.Fatal("tls.crt wasn't generated")
	}
	ok(t, "apply", "g", dir, "-n", ns, "--yes", "--set", "x=1")
	if again := kubectl(t, "-n", ns, "get", "secret", "tls", "-o", "jsonpath={.data.tls\\.crt}"); again != crt {
		t.Fatal("a later apply changed a generated key")
	}
}
