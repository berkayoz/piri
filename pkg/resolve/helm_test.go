package resolve_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/helmcompat/helmtest"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/registry/registrytest"
	"piri.dev/piri/pkg/resolve"
)

func writePkg(t *testing.T, deps string) string {
	t.Helper()
	dir := t.TempDir()
	m := "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: app\n  version: 1.0.0\nspec:\n  dependencies:\n" + deps
	if err := os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.star"), []byte("def main(ctx):\n    return []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHelmDependencyFromOCI(t *testing.T) {
	ch, err := helmcompat.LoadPath("../helmcompat/testdata/demo")
	if err != nil {
		t.Fatal(err)
	}
	host := registrytest.Start(t)
	opts := registry.Options{PlainHTTP: []string{host}}
	client, err := registry.NewClient(opts)
	if err != nil {
		t.Fatal(err)
	}
	md := helmtest.PushOCI(t, client, "oci://"+host+"/charts", ch)
	dir := writePkg(t, "    - name: db\n      helm: {repo: oci://"+host+"/charts, chart: demo, allowNondeterministic: true}\n      version: \">=0.1.0\"\n")

	rs := &resolve.Resolver{CacheDir: t.TempDir(), Registry: opts}
	if _, err := rs.Resolve(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "run piri deps update") {
		t.Fatalf("unlocked: %v", err)
	}
	lf, err := rs.Update(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if e := lf.Packages["db"]; e.Digest != md || e.Version != "0.1.0" || e.Helm.Repo != "oci://"+host+"/charts" || e.Helm.AllowNondeterministic {
		t.Fatalf("entry %+v", e)
	}
	if err := lf.Write(dir); err != nil {
		t.Fatal(err)
	}
	tree, err := rs.Resolve(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	db := tree.Deps["db"]
	if !db.IsChart() || db.Digest != md || !strings.HasSuffix(db.Ref, "/charts/demo:0.1.0@"+md) || !db.Helm.AllowNondeterministic {
		t.Fatalf("node %+v", db)
	}
	if got := db.Manifest().Spec.CRDs.TypesOnly; len(got) != 1 {
		t.Errorf("the chart's CRDs must be types: %v", got)
	}

	// allowNondeterministic doesn't change what's pinned.
	data, _ := os.ReadFile(filepath.Join(dir, "piri.yaml"))
	_ = os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte(strings.Replace(string(data), ", allowNondeterministic: true", "", 1)), 0o644)
	if err := resolve.CheckLock(dir); err != nil {
		t.Errorf("allowNondeterministic must not invalidate the lock: %v", err)
	}
	_ = os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte(strings.Replace(string(data), "chart: demo", "chart: other", 1)), 0o644)
	if err := resolve.CheckLock(dir); err == nil || !strings.Contains(err.Error(), "lockfile out of date") {
		t.Errorf("a different chart must invalidate the lock: %v", err)
	}
}

func TestDirectChartRoot(t *testing.T) {
	ch, err := helmcompat.LoadPath("../helmcompat/testdata/demo")
	if err != nil {
		t.Fatal(err)
	}
	ch, _ = helmcompat.Load(ch.Archive)
	repo := helmtest.Repo(t, ch)
	var resolved []string
	rs := &resolve.Resolver{CacheDir: t.TempDir(), Resolved: func(from, to string) { resolved = append(resolved, from+" -> "+to) }}
	tree, err := rs.Resolve(context.Background(), repo+"/demo")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if tree.RepoRef != repo+"/demo:0.1.0" || tree.Digest != ch.Digest || tree.PinnedRef() != tree.RepoRef {
		t.Errorf("root %+v", tree)
	}
	if c := tree.Deps[resolve.ChartAlias]; c == nil || !c.IsChart() {
		t.Fatalf("the wrapper's chart dependency: %+v", tree.Deps)
	}
	if len(resolved) != 1 || !strings.Contains(resolved[0], "demo from "+repo+" *") {
		t.Errorf("resolution log: %q", resolved)
	}
	rs.Version = "0.1.0"
	if _, err := rs.Resolve(context.Background(), repo+"/demo:0.1.0"); err == nil {
		t.Error("a version in the reference and --version together must fail")
	}
}
