// Package testing implements `piri test` (docs/10-testing.md): values
// snapshot cases (tests/values/*.yaml against tests/snapshots/) and
// Starlark unit tests (tests/*_test.star), run against every Kubernetes
// version in the package's range.
package testing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/testcase"
	"piri.dev/piri/pkg/values"
)

// SnapshotDir holds snapshots, relative to the package root.
const SnapshotDir = "tests/snapshots"

// Options configures a test run.
type Options struct {
	// Dir is the package directory.
	Dir string
	// KubeVersions are the minors to test against. Empty means every
	// bundled minor within spec.kube.versions.
	KubeVersions []string
	// Update rewrites snapshots instead of comparing them.
	Update bool
	// Run selects tests and cases whose name matches (nil: all). Case
	// names are "values/<case>", test names "<file>:<function>".
	Run *regexp.Regexp
	// Base holds render options shared by every render (profile flags,
	// limits). Package, values, release and kube version are set per
	// render.
	Base render.Request
	// Out receives the report.
	Out io.Writer
}

// Summary counts results.
type Summary struct {
	Passed, Failed int
	// Updated lists snapshot files written or removed with Update.
	Updated []string
}

// resolver is the resolver renders use.
func (o *Options) resolver() *resolve.Resolver {
	if o.Base.Resolver == nil {
		o.Base.Resolver = &resolve.Resolver{}
	}
	return o.Base.Resolver
}

// Runner runs the tests of one package.
type Runner struct {
	opts     Options
	m        *manifest.Manifest
	versions []string // "" means the default profile
	sum      Summary
	closers  []*resolve.Node
}

// Run runs every test and case of the package.
func Run(opts Options) (*Summary, error) {
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	tree, err := opts.resolver().Resolve(context.Background(), opts.Dir)
	if err != nil {
		return nil, err
	}
	tree.Close()
	r := &Runner{opts: opts, m: tree.Manifest()}
	if r.m.Spec.Type != manifest.TypeApplication {
		return nil, fmt.Errorf("%s is a library package; piri test runs application packages (test libraries through an application that loads them)", r.m.Metadata.Name)
	}
	if r.versions, err = r.kubeVersions(); err != nil {
		return nil, err
	}
	defer func() {
		for _, c := range r.closers {
			c.Close()
		}
	}()
	if err := r.runCases(); err != nil {
		return nil, err
	}
	if err := r.runUnitTests(); err != nil {
		return nil, err
	}
	return &r.sum, nil
}

func (r *Runner) kubeVersions() ([]string, error) {
	if len(r.opts.KubeVersions) > 0 {
		return r.opts.KubeVersions, nil
	}
	if r.opts.Base.ProfileFile != "" || r.opts.Base.Profile != nil {
		return []string{""}, nil
	}
	vs, err := profile.BundledIn(r.m.Spec.Kube.Versions)
	if err != nil {
		return nil, fmt.Errorf("spec.kube.versions: %v", err)
	}
	if r.m.Spec.Kube.Versions == "" {
		// No range: the default profile only.
		return []string{""}, nil
	}
	if len(vs) == 0 {
		return nil, fmt.Errorf("no bundled Kubernetes version is within spec.kube.versions %q; pass --kube-versions", r.m.Spec.Kube.Versions)
	}
	return vs, nil
}

func label(version string) string {
	if version == "" {
		return "default profile"
	}
	return "Kubernetes " + version
}

// request returns the render request for one version.
func (r *Runner) request(version string) render.Request {
	req := r.opts.Base
	req.Package = r.opts.Dir
	req.SkipPolicy = true
	req.Debug = nil
	req.Layers = append([]*values.Values(nil), req.Layers...)
	if version != "" {
		req.KubeVersion = version
	}
	return req
}

func (r *Runner) selected(name string) bool { return r.opts.Run == nil || r.opts.Run.MatchString(name) }

func (r *Runner) pass(name, detail string) {
	r.sum.Passed++
	if detail != "" {
		detail = " (" + detail + ")"
	}
	fmt.Fprintf(r.opts.Out, "PASS %s%s\n", name, detail)
}

func (r *Runner) fail(name string, msgs ...string) {
	r.sum.Failed++
	fmt.Fprintf(r.opts.Out, "FAIL %s\n", name)
	for _, m := range msgs {
		fmt.Fprintln(r.opts.Out, indent(m))
	}
}

func versionsDetail(vs []string) string {
	if len(vs) == 1 {
		return label(vs[0])
	}
	return "Kubernetes " + strings.Join(vs, ", ")
}

// runCases runs the values snapshot cases.
func (r *Runner) runCases() error {
	cases, err := testcase.Discover(r.opts.Dir)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, c := range cases {
		known[c.Name+".yaml"] = true
		name := "values/" + c.Name
		if !r.selected(name) {
			continue
		}
		versions := r.versions
		if c.Kube != "" {
			versions = []string{c.Kube}
		}
		outputs := make([]string, len(versions))
		var failures []string
		for i, v := range versions {
			req := r.request(v)
			req.ValuesFiles = []string{c.Path}
			if c.Release != "" {
				req.ReleaseName = c.Release
			}
			if c.Namespace != "" {
				req.Namespace = c.Namespace
			}
			req.APIVersions = append(append([]string(nil), req.APIVersions...), c.APIVersions...)
			res, err := render.Render(req)
			switch {
			case c.ExpectError != "" && err == nil:
				failures = append(failures, fmt.Sprintf("%s: expected an error containing %q, but the render succeeded", label(v), c.ExpectError))
			case c.ExpectError != "" && !strings.Contains(err.Error(), c.ExpectError):
				failures = append(failures, fmt.Sprintf("%s: expected an error containing %q, got:\n%s", label(v), c.ExpectError, indent(err.Error())))
			case c.ExpectError == "" && err != nil:
				failures = append(failures, fmt.Sprintf("%s: %s", label(v), err))
			case err == nil:
				if outputs[i], err = res.YAML(render.OutputOptions{}); err != nil {
					failures = append(failures, fmt.Sprintf("%s: %v", label(v), err))
				}
			}
		}
		if len(failures) > 0 || c.ExpectError != "" {
			if len(failures) > 0 {
				r.fail(name, failures...)
			} else {
				r.pass(name, "expected error, "+versionsDetail(versions))
			}
			continue
		}
		if msg := versionDifference(versions, outputs, "pin the case to one version with a `# piri:test kube=<version>` directive, or make the output the same"); msg != "" {
			r.fail(name, msg)
			continue
		}
		rel := filepath.ToSlash(filepath.Join(SnapshotDir, c.Name+".yaml"))
		if msg := r.compareSnapshot(rel, outputs[0]); msg != "" {
			r.fail(name, msg)
			continue
		}
		r.pass(name, versionsDetail(versions))
	}
	// Snapshots without a case are stale.
	if r.opts.Run == nil {
		files, _ := filepath.Glob(filepath.Join(r.opts.Dir, SnapshotDir, "*.yaml"))
		sort.Strings(files)
		for _, f := range files {
			if known[filepath.Base(f)] {
				continue
			}
			rel := filepath.ToSlash(filepath.Join(SnapshotDir, filepath.Base(f)))
			if r.opts.Update {
				if err := os.Remove(f); err != nil {
					return err
				}
				r.sum.Updated = append(r.sum.Updated, rel+" (removed)")
				continue
			}
			r.fail("snapshots", fmt.Sprintf("%s has no case in %s; remove it or run with --update-snapshots", rel, testcase.Dir))
		}
	}
	return nil
}

// versionDifference reports outputs that differ between versions.
func versionDifference(versions, outputs []string, hint string) string {
	for i := 1; i < len(outputs); i++ {
		if outputs[i] != outputs[0] {
			d := unifiedDiff(label(versions[0]), label(versions[i]), outputs[0], outputs[i])
			return fmt.Sprintf("the output differs between %s and %s, but snapshots are shared across versions\n= hint: %s\n%s", label(versions[0]), label(versions[i]), hint, d)
		}
	}
	return ""
}

// compareSnapshot compares (or, with Update, writes) one snapshot file and
// returns a failure message, or "".
func (r *Runner) compareSnapshot(rel, content string) string {
	path := filepath.Join(r.opts.Dir, filepath.FromSlash(rel))
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err.Error()
	}
	if string(old) == content {
		return ""
	}
	if r.opts.Update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err.Error()
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return err.Error()
		}
		r.sum.Updated = append(r.sum.Updated, rel)
		return ""
	}
	if !exists {
		return fmt.Sprintf("snapshot %s does not exist; run piri test --update-snapshots to create it", rel)
	}
	return fmt.Sprintf("snapshot %s differs (run piri test --update-snapshots to accept):\n%s", rel, unifiedDiff(rel, "rendered", string(old), content))
}

// runUnitTests runs tests/*_test.star.
func (r *Runner) runUnitTests() error {
	files, err := filepath.Glob(filepath.Join(r.opts.Dir, "tests", "*_test.star"))
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		rel := "tests/" + filepath.Base(f)
		if err := r.runFile(rel); err != nil {
			return err
		}
	}
	return nil
}

// testNames lists test_* functions in definition order.
func testNames(dir, rel string) ([]string, error) {
	src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	f, err := eval.FileOptions.Parse(rel, src, 0)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, st := range f.Stmts {
		if d, ok := st.(*syntax.DefStmt); ok && strings.HasPrefix(d.Name.Name, "test_") {
			names = append(names, d.Name.Name)
		}
	}
	return names, nil
}

type unitResult struct {
	failures []string // per failing version
}

func (r *Runner) runFile(rel string) error {
	names, err := testNames(r.opts.Dir, rel)
	if err != nil {
		r.fail(rel, err.Error())
		return nil
	}
	var selected []string
	for _, n := range names {
		if r.selected(strings.TrimPrefix(rel, "tests/") + ":" + n) {
			selected = append(selected, n)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	results := map[string]*unitResult{}
	for _, n := range selected {
		results[n] = &unitResult{}
	}
	snaps := &snapshotSet{file: strings.TrimSuffix(filepath.Base(rel), ".star"), entries: map[string]*snapshotEntry{}}
	for _, v := range r.versions {
		ev, globals, err := r.loadTestFile(rel, v)
		if err != nil {
			for _, n := range selected {
				results[n].failures = append(results[n].failures, fmt.Sprintf("%s: %s", label(v), err))
			}
			continue
		}
		for _, n := range selected {
			fn, ok := globals[n].(starlark.Callable)
			if !ok {
				continue
			}
			run := &testRun{runner: r, file: rel, test: n, version: v, snaps: snaps}
			th := ev.Thread()
			th.Uncancel()
			th.SetMaxExecutionSteps(th.ExecutionSteps() + r.stepBudget())
			if _, err := ev.Call(fn, newT(run, r.m, ev.TestType())); err != nil {
				results[n].failures = append(results[n].failures, fmt.Sprintf("%s: %s", label(v), ev.Diagnose("test", err)))
			}
		}
	}
	snapFailures := snaps.finish(r)
	for _, n := range selected {
		name := strings.TrimPrefix(rel, "tests/") + ":" + n
		fs := append(results[n].failures, snapFailures[n]...)
		if len(fs) > 0 {
			r.fail(name, fs...)
		} else {
			r.pass(name, versionsDetail(r.versions))
		}
	}
	return nil
}

func (r *Runner) stepBudget() uint64 {
	if r.opts.Base.MaxSteps > 0 {
		return r.opts.Base.MaxSteps
	}
	return eval.DefaultMaxSteps
}

// loadTestFile evaluates a test file in the package (it may load package
// files) against one Kubernetes version.
func (r *Runner) loadTestFile(rel, version string) (*eval.Evaluator, starlark.StringDict, error) {
	tree, err := r.opts.resolver().Resolve(context.Background(), r.opts.Dir)
	if err != nil {
		return nil, nil, err
	}
	// Package files are read lazily, but the test run is short: close at exit.
	r.closers = append(r.closers, tree)
	prof := r.opts.Base.Profile
	if prof == nil {
		v := version
		if v == "" {
			v = r.m.Spec.Kube.DefaultProfile
		}
		if v == "" {
			v = kubedataNewest()
		}
		if prof, err = profile.New(v, r.opts.Base.APIVersions); err != nil {
			return nil, nil, err
		}
	}
	ev, err := eval.New(eval.Options{Root: tree, Profile: prof, MaxSteps: r.stepBudget()})
	if err != nil {
		return nil, nil, err
	}
	globals, err := ev.LoadModule(rel)
	if err != nil {
		return nil, nil, ev.Diagnose("test", err)
	}
	return ev, globals, nil
}

// snapshotSet collects t.snapshot() calls of one test file across versions.
type snapshotSet struct {
	file    string // "main_test"
	entries map[string]*snapshotEntry
	order   []string
}

type snapshotEntry struct {
	test     string
	pos      string
	versions []string
	outputs  []string
}

func (s *snapshotSet) record(run *testRun, name, content, pos string) error {
	e := s.entries[name]
	if e == nil {
		e = &snapshotEntry{test: run.test, pos: pos}
		s.entries[name] = e
		s.order = append(s.order, name)
	} else if e.test != run.test {
		return fmt.Errorf("snapshot %q is also taken by %s", name, e.test)
	}
	for _, v := range e.versions {
		if v == run.version {
			return fmt.Errorf("snapshot %q is taken twice in one test", name)
		}
	}
	e.versions = append(e.versions, run.version)
	e.outputs = append(e.outputs, content)
	return nil
}

// finish compares or writes the snapshots and returns failures by test.
func (s *snapshotSet) finish(r *Runner) map[string][]string {
	out := map[string][]string{}
	for _, name := range s.order {
		e := s.entries[name]
		rel := filepath.ToSlash(filepath.Join(SnapshotDir, s.file, name+".yaml"))
		if msg := versionDifference(e.versions, e.outputs, "pass kube_version = ... to t.render() to pin the snapshot to one version"); msg != "" {
			out[e.test] = append(out[e.test], fmt.Sprintf("t.snapshot(%q) at %s: %s", name, e.pos, msg))
			continue
		}
		if msg := r.compareSnapshot(rel, e.outputs[0]); msg != "" {
			out[e.test] = append(out[e.test], msg)
		}
	}
	return out
}

func kubedataNewest() string {
	avail := kubedata.Available()
	return avail[len(avail)-1]
}
