package starhost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.starlark.net/hostapi"

	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/resolve"
)

// isolate points the user's directories at temporary ones, so that
// nothing reads or writes the real ones.
func isolate(t *testing.T) {
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "STARLARK_HOSTS_PATH"} {
		t.Setenv(v, t.TempDir())
	}
}

// serve runs the driver on the package in dir, as starlark-lsp does,
// and returns the response it writes.
func serve(t *testing.T, dir, cache string) *hostapi.Response {
	t.Helper()
	req, _ := json.Marshal(&hostapi.Request{Version: 1, Root: dir, Marker: "piri.yaml", InterfaceVersions: []int{1}})
	var out bytes.Buffer
	if err := hostapi.Serve(context.Background(), bytes.NewReader(req), &out, Handler(Options{CacheDir: cache})); err != nil {
		t.Fatal(err)
	}
	resp, err := hostapi.ParseResponse(out.Bytes())
	if err != nil {
		t.Fatalf("%v\n%s", err, out.Bytes())
	}
	return resp
}

// tree lists the files and directories under dir, with their sizes and
// modification times.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, fmt.Sprintf("%s %v %d %v", rel, d.IsDir(), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pkgNamed(resp *hostapi.Response, name string) *hostapi.Package {
	for _, p := range resp.Packages {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// abs returns a path of a response as an absolute file name.
func abs(root, p string) string {
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return filepath.Clean(p)
}

type predecl struct{ files, iface string }

// envs returns the predeclared entries of a package, with the interface
// files relative to dir.
func envs(t *testing.T, p *hostapi.Package, dir string) []predecl {
	t.Helper()
	var out []predecl
	for _, e := range p.Predeclared {
		rel, err := filepath.Rel(dir, filepath.FromSlash(e.Interface))
		if err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("%s: interface %s is not in %s", p.Name, e.Interface, dir)
		}
		out = append(out, predecl{e.Files, filepath.ToSlash(rel)})
	}
	return out
}

// checkFiles checks that the files and directories that the response
// names exist.
func checkFiles(t *testing.T, root string, resp *hostapi.Response) {
	t.Helper()
	for _, p := range resp.Packages {
		names := []string{p.Root}
		for _, d := range p.Labels {
			names = append(names, d)
		}
		for _, e := range p.Predeclared {
			names = append(names, e.Interface)
		}
		for _, n := range names {
			if _, err := os.Stat(abs(root, n)); err != nil {
				t.Errorf("package %s: %v", p.Name, err)
			}
		}
	}
}

// The driver describes the examples: their packages and dependencies,
// labels, environments and inputs, with files in the cache only.
func TestDescribeExamples(t *testing.T) {
	isolate(t)
	ex := copyExamples(t)
	before := tree(t, ex)
	cache := t.TempDir()
	editor := filepath.Join(cache, "editor")
	sharedLabels := []string{"@crd", "@k8s", "@std"}

	type want struct {
		packages []string // names after the shared ones
		labels   map[string][]string
		roots    map[string]string
		envs     map[string][]predecl
		inputs   []string
	}
	app := func(id string) []predecl {
		return []predecl{
			{"tests/*_test.star", "env/" + id + "/test.stari"},
			{"schema.star", "env/" + id + "/schema.stari"},
			{"**/*.star", "env/" + id + "/package.stari"},
		}
	}
	library := func(id string) []predecl {
		return []predecl{
			{"tests/*_test.star", "env/" + id + "/test.stari"},
			{"**/*.star", "env/" + id + "/library.stari"},
		}
	}
	for name, w := range map[string]want{
		"webapp": {
			packages: []string{"//"},
			labels:   map[string][]string{"//": sharedLabels},
			roots:    map[string]string{"//": "."},
			envs:     map[string][]predecl{"//": app("root")},
			inputs:   []string{"piri.lock", "piri.yaml", "schema.star"},
		},
		"podinfo": {
			packages: []string{"//", "@redis", "@monitoring"},
			labels: map[string][]string{
				"//":          append(slices.Clone(sharedLabels), "@monitoring", "@redis"),
				"@redis":      sharedLabels,
				"@monitoring": sharedLabels,
			},
			roots: map[string]string{
				"//":          ".",
				"@redis":      filepath.ToSlash(filepath.Join(ex, "redis")),
				"@monitoring": filepath.ToSlash(filepath.Join(ex, "monitoring")),
			},
			envs: map[string][]predecl{
				"//":          app("root"),
				"@redis":      app("redis"),
				"@monitoring": library("monitoring"),
			},
			inputs: []string{
				"../monitoring/crds/*.yaml", "../monitoring/piri.lock", "../monitoring/piri.yaml", "../monitoring/schema.star",
				"../redis/piri.lock", "../redis/piri.yaml", "../redis/schema.star",
				"crds/*.yaml", "piri.lock", "piri.yaml", "schema.star",
			},
		},
		"monitoring": {
			packages: []string{"//"},
			labels:   map[string][]string{"//": sharedLabels},
			roots:    map[string]string{"//": "."},
			envs:     map[string][]predecl{"//": library("root")},
			inputs:   []string{"crds/*.yaml", "piri.lock", "piri.yaml", "schema.star"},
		},
		"metrics-server": {
			packages: []string{"//", "@monitoring"},
			labels: map[string][]string{
				"//":          append(slices.Clone(sharedLabels), "@monitoring"),
				"@monitoring": sharedLabels,
			},
			roots: map[string]string{"//": ".", "@monitoring": filepath.ToSlash(filepath.Join(ex, "monitoring"))},
			envs:  map[string][]predecl{"//": app("root"), "@monitoring": library("monitoring")},
			inputs: []string{
				"../monitoring/crds/*.yaml", "../monitoring/piri.lock", "../monitoring/piri.yaml", "../monitoring/schema.star",
				"crds/*.yaml", "piri.lock", "piri.yaml", "schema.star",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(ex, name)
			resp := serve(t, dir, cache)
			for _, d := range resp.Diagnostics {
				t.Errorf("diagnostic: %+v", d)
			}
			var names []string
			for _, p := range resp.Packages {
				names = append(names, p.Name)
			}
			if wantNames := append([]string{"@k8s", "@piri", "@std", "@piri-types"}, w.packages...); !slices.Equal(names, wantNames) {
				t.Fatalf("packages = %v, want %v", names, wantNames)
			}
			checkFiles(t, dir, resp)

			// The shared packages: @std files have piri's std environment.
			std := pkgNamed(resp, "@std")
			shared := filepath.Dir(filepath.FromSlash(std.Root))
			if filepath.Dir(shared) != filepath.Join(editor, "shared") {
				t.Errorf("@std root %s is not in %s", std.Root, filepath.Join(editor, "shared"))
			}
			if got := envs(t, std, shared); !slices.Equal(got, []predecl{{"**/*.star", "piri/env/std.stari"}}) {
				t.Errorf("@std predeclared = %v", got)
			}
			if _, err := os.Stat(filepath.Join(shared, "std", "objects.star")); err != nil {
				t.Error(err)
			}
			for _, n := range []string{"@k8s", "@piri", "@std"} {
				if got := slices.Sorted(maps.Keys(pkgNamed(resp, n).Labels)); !slices.Equal(got, []string{"@k8s", "@piri", "@std"}) {
					t.Errorf("%s labels = %v", n, got)
				}
			}

			// The generated files of the package are a package of
			// their own, in the cache.
			types := pkgNamed(resp, "@piri-types")
			pkgDir := filepath.FromSlash(types.Root)
			if filepath.Dir(pkgDir) != filepath.Join(editor, "pkg") {
				t.Errorf("@piri-types root %s is not in %s", pkgDir, filepath.Join(editor, "pkg"))
			}
			if got := slices.Sorted(maps.Keys(types.Labels)); !slices.Equal(got, []string{"@crd", "@k8s", "@piri", "@std"}) {
				t.Errorf("@piri-types labels = %v", got)
			}
			if types.Labels["@crd"] != filepath.ToSlash(filepath.Join(pkgDir, "crd")) {
				t.Errorf("@crd = %s", types.Labels["@crd"])
			}

			for _, n := range w.packages {
				p := pkgNamed(resp, n)
				if got := slices.Sorted(maps.Keys(p.Labels)); !slices.Equal(got, slices.Sorted(slices.Values(w.labels[n]))) {
					t.Errorf("%s labels = %v, want %v", n, got, w.labels[n])
				}
				if p.Root != w.roots[n] {
					t.Errorf("%s root = %s, want %s", n, p.Root, w.roots[n])
				}
				if got := envs(t, p, pkgDir); !slices.Equal(got, w.envs[n]) {
					t.Errorf("%s predeclared = %v, want %v", n, got, w.envs[n])
				}
				if p.RepoDefault != "lib.star" {
					t.Errorf("%s repoDefault = %q", n, p.RepoDefault)
				}
				if !reflect.DeepEqual(p.Dialect, dialect()) || !p.Dialect.Options().CheckUntypedCalls || !p.Dialect.Options().Set {
					t.Errorf("%s dialect = %+v", n, p.Dialect)
				}
				// A dependency's label is the root of its package.
				for a, d := range p.Labels {
					if a == "@k8s" || a == "@std" || a == "@crd" {
						continue
					}
					prefix := "@"
					if n != "//" {
						prefix = n + "/"
					}
					dep := pkgNamed(resp, prefix+a[1:])
					if dep == nil || abs(dir, dep.Root) != abs(dir, d) {
						t.Errorf("%s: label %s = %s is not the root of its package", n, a, d)
					}
				}
			}
			if !slices.Equal(resp.Inputs, w.inputs) {
				t.Errorf("inputs = %q, want %q", resp.Inputs, w.inputs)
			}
		})
	}
	// CRD types are in @crd.
	matches, _ := filepath.Glob(filepath.Join(editor, "pkg", "*", "crd", "monitoring.coreos.com", "v1.stari"))
	if len(matches) == 0 {
		t.Errorf("no @crd//monitoring.coreos.com/v1.stari in %s", editor)
	}
	if after := tree(t, ex); !slices.Equal(before, after) {
		t.Errorf("the driver changed the examples:\n%s", diffLines(before, after))
	}
	// Describing a package again writes nothing new.
	cacheBefore := tree(t, cache)
	serve(t, filepath.Join(ex, "podinfo"), cache)
	if after := tree(t, cache); !slices.Equal(cacheBefore, after) {
		t.Errorf("the second query changed the cache:\n%s", diffLines(cacheBefore, after))
	}
}

func diffLines(a, b []string) string {
	var sb strings.Builder
	for _, x := range a {
		if !slices.Contains(b, x) {
			fmt.Fprintf(&sb, "-%s\n", x)
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) {
			fmt.Fprintf(&sb, "+%s\n", x)
		}
	}
	return sb.String()
}

// Queries for several packages may run at once on one cache.
func TestDescribeConcurrently(t *testing.T) {
	isolate(t)
	ex := copyExamples(t)
	cache := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			name := []string{"webapp", "podinfo"}[i%2]
			if _, err := Describe(context.Background(), filepath.Join(ex, name), Options{CacheDir: cache}); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(cache, "editor", "*", ".tmp-*"))
	if len(leftovers) > 0 {
		t.Errorf("temporary directories left: %v", leftovers)
	}
}

// writeFile writes a file of a test package.
func writeFile(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A dependency that isn't in the cache is left out, with a diagnostic
// on its line of piri.yaml; the driver doesn't fetch it.
func TestDescribeMissingDependency(t *testing.T) {
	isolate(t)
	ex := copyExamples(t)
	dir := filepath.Join(ex, "webapp")
	data, err := os.ReadFile(filepath.Join(dir, "piri.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := string(data) + `  dependencies:
    - name: monitoring
      path: ../monitoring
    - name: pg
      ref: oci://registry.invalid/charts/pg
      version: ^1.0.0
`
	writeFile(t, filepath.Join(dir, "piri.yaml"), m)
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	secs, err := resolve.Sections(pkg)
	pkg.Close()
	if err != nil {
		t.Fatal(err)
	}
	lf := &lock.File{LockVersion: lock.Version, ManifestDigest: lock.ManifestDigest(secs), Packages: map[string]*lock.Entry{
		"pg": {Ref: "oci://registry.invalid/charts/pg", Version: "1.2.0", Digest: "sha256:" + strings.Repeat("ab", 32)},
	}}
	if err := lf.Write(dir); err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	resp := serve(t, dir, cache)
	if len(resp.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	d := resp.Diagnostics[0]
	line := strings.Count(m[:strings.Index(m, "name: pg")], "\n") + 1
	if d.File != "piri.yaml" || d.Line != line || d.Col != 13 || d.Severity != "" ||
		!strings.Contains(d.Message, "dependency pg is not available") || !strings.Contains(d.Message, "piri deps build") {
		t.Errorf("diagnostic = %+v, want piri.yaml:%d:13", d, line)
	}
	// The rest of the tree is described.
	root := pkgNamed(resp, "//")
	if root == nil || pkgNamed(resp, "@monitoring") == nil {
		t.Fatalf("packages = %+v", resp.Packages)
	}
	if _, ok := root.Labels["@pg"]; ok {
		t.Errorf("the missing dependency has a label")
	}
	if _, ok := root.Labels["@monitoring"]; !ok {
		t.Errorf("no @monitoring label")
	}
	// Fetching it changes an input.
	if blobs := filepath.ToSlash(filepath.Join(cache, "blobs", "sha256", "*")); !slices.Contains(resp.Inputs, blobs) {
		t.Errorf("inputs %q lack %s", resp.Inputs, blobs)
	}
	checkFiles(t, dir, resp)

	// A path dependency whose directory is missing.
	writeFile(t, filepath.Join(dir, "piri.yaml"), string(data)+`  dependencies:
    - name: gone
      path: ../gone
`)
	os.Remove(filepath.Join(dir, "piri.lock"))
	resp = serve(t, dir, cache)
	if len(resp.Diagnostics) != 1 || !strings.Contains(resp.Diagnostics[0].Message, "dependency gone is not available") || resp.Diagnostics[0].Line == 0 {
		t.Errorf("diagnostics = %+v", resp.Diagnostics)
	}
	if !slices.Contains(resp.Inputs, "../gone/piri.yaml") {
		t.Errorf("inputs %q lack ../gone/piri.yaml", resp.Inputs)
	}
}

// Errors in the package's files are diagnostics, and the package is
// described as well as they allow.
func TestDescribeErrors(t *testing.T) {
	isolate(t)
	ex := copyExamples(t)
	cache := t.TempDir()
	dir := filepath.Join(ex, "webapp")

	t.Run("schema", func(t *testing.T) {
		schema, err := os.ReadFile(filepath.Join(dir, "schema.star"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Count(string(schema), "\n")
		writeFile(t, filepath.Join(dir, "schema.star"), string(schema)+"\nboom = 1 // 0\n")
		defer writeFile(t, filepath.Join(dir, "schema.star"), string(schema))
		resp := serve(t, dir, cache)
		if len(resp.Diagnostics) != 1 {
			t.Fatalf("diagnostics = %+v", resp.Diagnostics)
		}
		d := resp.Diagnostics[0]
		if d.File != "schema.star" || d.Line != lines+2 || d.Col != 10 || !strings.Contains(d.Message, "division by zero") {
			t.Errorf("diagnostic = %+v, want schema.star:%d:10", d, lines+2)
		}
		// The package still has its environments; Values is Any.
		root := pkgNamed(resp, "//")
		if root == nil || len(root.Predeclared) != 3 {
			t.Fatalf("packages = %+v", resp.Packages)
		}
		env, err := os.ReadFile(filepath.FromSlash(root.Predeclared[2].Interface))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(env), "\ntype Values = Any\n") || !strings.Contains(string(env), "\nCtx = _Ctx\n") {
			t.Errorf("package environment:\n%s", env)
		}
		checkFiles(t, dir, resp)
	})

	t.Run("manifest", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join(dir, manifest.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer writeFile(t, filepath.Join(dir, manifest.FileName), string(data))
		for _, tc := range []struct {
			data string
			line int
			msg  string
		}{
			{"apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata: [\n", 3, "yaml"},
			{strings.Replace(string(data), "name: webapp", "name: Web_App", 1), 0, "metadata.name"},
			{string(data) + "  bogus: 1\n", 0, "bogus"},
		} {
			writeFile(t, filepath.Join(dir, manifest.FileName), tc.data)
			resp := serve(t, dir, cache)
			if len(resp.Diagnostics) != 1 {
				t.Fatalf("diagnostics = %+v", resp.Diagnostics)
			}
			d := resp.Diagnostics[0]
			if d.File != "" || (tc.line != 0 && d.Line != tc.line) || !strings.Contains(d.Message, tc.msg) {
				t.Errorf("diagnostic = %+v, want line %d, %q", d, tc.line, tc.msg)
			}
			// A minimal description: the root, with the names
			// piri predeclares in every file.
			root := pkgNamed(resp, "//")
			if root == nil || root.Root != "." || len(root.Predeclared) != 1 ||
				!strings.HasSuffix(root.Predeclared[0].Interface, "/piri/env/std.stari") {
				t.Errorf("packages = %+v", resp.Packages)
			}
			if !slices.Equal(resp.Inputs, []string{"piri.yaml", "piri.lock"}) {
				t.Errorf("inputs = %q", resp.Inputs)
			}
			checkFiles(t, dir, resp)
		}
	})

	t.Run("lock", func(t *testing.T) {
		writeFile(t, filepath.Join(dir, "piri.lock"), "lockVersion: 1\nmanifestDigest: sha256:"+strings.Repeat("0", 64)+"\n")
		defer os.Remove(filepath.Join(dir, "piri.lock"))
		resp := serve(t, dir, cache)
		if len(resp.Diagnostics) != 1 || resp.Diagnostics[0].File != "piri.lock" || !strings.Contains(resp.Diagnostics[0].Message, "piri deps update") {
			t.Fatalf("diagnostics = %+v", resp.Diagnostics)
		}
		if root := pkgNamed(resp, "//"); root == nil || len(root.Predeclared) != 3 {
			t.Errorf("packages = %+v", resp.Packages)
		}
	})
}
