package cli

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/testcase"
)

type lintReport struct {
	errors, warnings []*diag.Diagnostic
	// files names the package file a finding without a source location
	// is about (for the language server).
	files map[*diag.Diagnostic]string
	// static holds the static (types) errors reported so far: a file's
	// type errors fail every render that loads it, but are reported once.
	static map[string]bool
}

// once reports whether d is a static error already reported.
func (r *lintReport) once(d *diag.Diagnostic) bool {
	if d.Stage != "types" {
		return false
	}
	key := d.Location.String() + "\x00" + d.Message
	if r.static[key] {
		return true
	}
	if r.static == nil {
		r.static = map[string]bool{}
	}
	r.static[key] = true
	return false
}

// fileWarnf adds a warning about a package file.
func (r *lintReport) fileWarnf(file, format string, args ...any) {
	d := diag.New("lint", fmt.Sprintf(format, args...))
	d.Severity = diag.Warning
	if r.files == nil {
		r.files = map[*diag.Diagnostic]string{}
	}
	r.files[d] = file
	r.add(d, "")
}

func (r *lintReport) add(d *diag.Diagnostic, note string) {
	if r.once(d) {
		return
	}
	if note != "" && d.Stage != "types" {
		c := *d
		c.Notes = append(append([]string(nil), d.Notes...), note)
		d = &c
	}
	if d.Severity == diag.Warning {
		r.warnings = append(r.warnings, d)
	} else {
		r.errors = append(r.errors, d)
	}
}

func (r *lintReport) errorf(format string, args ...any) {
	r.add(diag.New("lint", fmt.Sprintf(format, args...)), "")
}

func (r *lintReport) warnf(format string, args ...any) {
	d := diag.New("lint", fmt.Sprintf(format, args...))
	d.Severity = diag.Warning
	r.add(d, "")
}

func newLintCmd(g *globals) *cobra.Command {
	var (
		f       renderFlags
		strict  bool
		against string
		output  string
	)
	cmd := &cobra.Command{
		Use:   "lint [package-dir]",
		Short: "Check a package: manifest, schema, formatting, and renders of every values case",
		Long: `lint renders the package with its defaults and with every tests/values/*.yaml case,
against each bundled Kubernetes version within spec.kube.versions.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			if output != "text" && output != "sarif" {
				return fmt.Errorf("--output must be text or sarif, got %q", output)
			}
			r := lintPackage(g, &f, dir)
			if against != "" {
				checkAgainst(cmd.Context(), g, dir, against, r)
			}
			r.errors, r.warnings = groupByVersion(r.errors), groupByVersion(r.warnings)
			if output == "sarif" {
				if err := writeSARIF(g.out, dir, r); err != nil {
					return err
				}
			} else {
				for _, d := range append(r.errors, r.warnings...) {
					fmt.Fprintln(g.out, d.Format())
				}
				fmt.Fprintf(g.out, "lint: %d error(s), %d warning(s)\n", len(r.errors), len(r.warnings))
			}
			if len(r.errors) > 0 || (strict && len(r.warnings) > 0) {
				return &exitError{code: ExitError, err: fmt.Errorf("lint failed")}
			}
			return nil
		},
	}
	f.register(cmd.Flags(), false)
	cmd.Flags().BoolVar(&strict, "strict", false, "treat warnings as errors")
	cmd.Flags().StringVarP(&output, "output", "o", "text", "text, or sarif (SARIF 2.1.0, for editors and code scanning)")
	cmd.Flags().StringVar(&against, "against", "", "a previous release of the package (oci://... or a path); report schema changes its version bump doesn't allow")
	return cmd
}

func lintPackage(g *globals, f *renderFlags, dir string) *lintReport {
	r := &lintReport{}
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		r.errorf("%v", err)
		return r
	}
	m := pkg.Manifest
	if !pkg.Exists("README.md") {
		r.warnf("README.md is missing")
	}
	schemaFile, err := eval.SchemaFileOf(pkg)
	if err != nil {
		r.errorf("%v", err)
	} else if schemaFile == "" && m.Spec.Type == "application" {
		r.warnf("no values schema (schema.star or values.schema.json); values are not validated")
	}
	if crds, err := crd.Load(pkg); err != nil {
		r.errorf("%v", err)
	} else {
		for _, c := range crds {
			for _, p := range c.MethodClashes() {
				r.fileWarnf(c.File, "%s: field %s has the name of an object method; obj.%s is the field, use @std//objects.%s(obj) for the method",
					c.Source(), p, p[strings.LastIndex(p, ".")+1:], p[strings.LastIndex(p, ".")+1:])
			}
		}
	}
	files, _ := pkg.Walk()
	pkg.Close()
	for _, file := range files {
		format := formatFile
		switch {
		case file == "piri.yaml":
			format = formatManifestFile
		case !strings.HasSuffix(file, ".star"):
			continue
		}
		changed, err := format(filepath.Join(dir, file), false)
		if err != nil {
			r.errorf("%s: %v", file, err)
		} else if changed {
			r.fileWarnf(file, "%s is not formatted (run piri fmt)", file)
		}
	}
	// Static errors of every file, including those no render loads.
	if req, err := f.request(g, dir); err == nil {
		req.Debug = nil
		for _, d := range render.Check(req) {
			r.add(d, "")
		}
	}
	if m.Spec.Type != "application" {
		return r
	}

	versions := []string{f.kubeVersion}
	if f.kubeVersion == "" && f.profileFile == "" {
		versions = lintKubeVersions(m.Spec.Kube.Versions, m.Spec.Kube.DefaultProfile, r)
	}
	cases, err := testcase.Discover(dir)
	if err != nil {
		r.errorf("%v", err)
	}
	for _, kv := range versions {
		base, err := f.request(g, dir)
		if err != nil {
			r.errorf("%v", err)
			return r
		}
		base.Debug = nil
		base.KubeVersion = kv
		label := "defaults"
		if kv != "" {
			label += " @ Kubernetes " + kv
		}
		if res := lintRender(r, base, label, ""); res != nil && res.Schema != nil && kv == versions[0] {
			for _, p := range schema.AnyPaths(res.Schema) {
				r.fileWarnf(schemaFile, "schema: %s is s.any(), so its values are not validated; prefer a specific type", p)
			}
		}
		for _, c := range cases {
			req := base
			req.ValuesFiles = []string{c.Path}
			if c.Release != "" {
				req.ReleaseName = c.Release
			}
			if c.Namespace != "" {
				req.Namespace = c.Namespace
			}
			req.APIVersions = append(append([]string(nil), req.APIVersions...), c.APIVersions...)
			if c.Kube != "" {
				if c.Kube != kv && kv != "" {
					continue
				}
				req.KubeVersion = c.Kube
			}
			label := filepath.Join(testcase.Dir, c.Name+".yaml")
			if kv != "" {
				label += " @ Kubernetes " + req.KubeVersion
			}
			lintRender(r, req, label, c.ExpectError)
		}
	}
	return r
}

func lintRender(r *lintReport, req render.Request, label, expectError string) *render.Result {
	res, err := render.Render(req)
	note := "while rendering " + label
	switch {
	case expectError != "" && err == nil:
		r.errorf("%s: expected an error containing %q, but the render succeeded", label, expectError)
	case expectError != "" && !strings.Contains(err.Error(), expectError):
		r.errorf("%s: expected an error containing %q, got:\n%v", label, expectError, err)
	case expectError == "" && err != nil:
		for _, d := range diag.Wrap("render", err) {
			r.add(d, note)
		}
	case err == nil:
		for _, w := range res.Warnings {
			// Generated-Secret warnings are for whoever applies the output,
			// not the package author; using the feature isn't a lint finding.
			if w.Stage == "render" {
				continue
			}
			r.add(w, note)
		}
		// Render again with every values map iterated in reverse to find
		// output that depends on map order (docs/04 "Determinism guarantees").
		rreq := req
		rreq.ReverseMapOrder = true
		if rev, rerr := render.Render(rreq); rerr == nil {
			for _, w := range render.OrderDependence(res, rev) {
				r.add(w, note)
			}
		}
	}
	return res
}

// lintKubeVersions returns the bundled Kubernetes versions inside the
// package's supported range. M0 bundles a single minor.
func lintKubeVersions(constraint, defaultProfile string, r *lintReport) []string {
	avail := kubedata.Available()
	if constraint == "" {
		return []string{""}
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return []string{""}
	}
	var out []string
	for _, minor := range avail {
		p, err := profile.New(minor, nil)
		if err != nil {
			continue
		}
		if c.Check(p.Version) {
			out = append(out, minor)
		}
	}
	if len(out) == 0 {
		r.warnf("no bundled Kubernetes version (%s) is within spec.kube.versions %q; rendering against %s",
			strings.Join(avail, ", "), constraint, orDefault(defaultProfile, "the default profile"))
		return []string{""}
	}
	return out
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

var kubeNoteRe = regexp.MustCompile(` @ Kubernetes ([0-9.]+)$`)

// groupByVersion merges diagnostics that differ only in the Kubernetes
// version of their "while rendering" note, so a finding is reported once
// with every version it occurs on.
func groupByVersion(ds []*diag.Diagnostic) []*diag.Diagnostic {
	var out []*diag.Diagnostic
	index := map[string]int{}
	versions := map[int][]string{}
	for _, d := range ds {
		if len(d.Notes) == 0 {
			out = append(out, d)
			continue
		}
		last := d.Notes[len(d.Notes)-1]
		m := kubeNoteRe.FindStringSubmatch(last)
		if m == nil {
			out = append(out, d)
			continue
		}
		c := *d
		c.Notes = append(append([]string(nil), d.Notes[:len(d.Notes)-1]...), strings.TrimSuffix(last, m[0]))
		key := c.Format()
		if i, ok := index[key]; ok {
			versions[i] = append(versions[i], m[1])
			continue
		}
		index[key] = len(out)
		versions[len(out)] = []string{m[1]}
		out = append(out, &c)
	}
	for i, vs := range versions {
		d := out[i]
		d.Notes[len(d.Notes)-1] += " @ Kubernetes " + strings.Join(vs, ", ")
	}
	return out
}
