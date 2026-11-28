package resolve

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"testing/fstest"

	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/render/canon"
)

// ChartAlias is the dependency alias of the chart in the package piri
// wraps around a directly installed Helm chart (docs/08 "Installing a Helm
// chart directly").
const ChartAlias = "chart"

// wrapperMain is the entrypoint of that package, as docs/08 shows it.
// notes() renders again with the same arguments, which is memoized.
const wrapperMain = `def main(ctx):
    return ctx.deps.chart.render(values = ctx.values.to_dict(), name = ctx.release.name)

def notes(ctx):
    return ctx.deps.chart.render(values = ctx.values.to_dict(), name = ctx.release.name).notes
`

// Fetcher returns the Helm chart fetcher (created on first use).
func (r *Resolver) Fetcher() (*helmcompat.Fetcher, error) {
	s, err := r.store()
	if err != nil {
		return nil, err
	}
	return &helmcompat.Fetcher{Store: s, HTTP: r.HTTP}, nil
}

// setRef records a pinned reference: Ref for OCI, RepoRef for charts
// from chart repositories.
func (n *Node) setRef(ref string) {
	if registry.IsRef(ref) {
		n.Ref = ref
	} else {
		n.RepoRef = ref
	}
}

// PinnedRef is the pinned reference of a package that came from a
// registry or chart repository; empty otherwise.
func (n *Node) PinnedRef() string {
	if n.Ref != "" {
		return n.Ref
	}
	return n.RepoRef
}

// IsChart reports whether the node is a Helm chart.
func (n *Node) IsChart() bool { return n.Chart != nil }

// chartNode wraps a chart as a package with no code: its manifest names
// the chart, and its files are the chart's CRDs, as typesOnly CRDs, so a
// parent can build their custom resources with @crd types (docs/04).
func chartNode(ch *helmcompat.Chart, dep *manifest.HelmDep, pin helmcompat.Pin) (*Node, error) {
	files := fstest.MapFS{}
	var typesOnly []string
	for _, f := range ch.CRDFiles {
		if !allCRDs(f.Data) {
			continue // applied as-is by the chart render, but not usable as types
		}
		name := path.Join("crds", fmt.Sprintf("%03d-%s", len(typesOnly), path.Base(f.Name)))
		files[name] = &fstest.MapFile{Data: f.Data, Mode: 0o644}
		typesOnly = append(typesOnly, name)
	}
	m := &manifest.Manifest{
		APIVersion: manifest.APIVersion, Kind: manifest.Kind,
		Metadata: manifest.Metadata{Name: ch.Name, Version: ch.Version, Description: ch.Description},
		Spec:     manifest.Spec{Type: manifest.TypeApplication, AppVersion: ch.AppVersion, CRDs: manifest.CRDs{TypesOnly: typesOnly}},
	}
	source := "Helm chart " + ch.Label()
	n := &Node{Pkg: pkgsrc.FromManifest(m, files, source, ch.Digest), Deps: map[string]*Node{}, Chart: ch, Helm: dep, Digest: pin.Digest}
	n.setRef(pin.Ref)
	return n, nil
}

func allCRDs(data []byte) bool {
	docs, err := canon.DecodeYAML(data)
	if err != nil {
		return false
	}
	n := 0
	for _, d := range docs {
		if d == nil {
			continue
		}
		m, ok := d.(map[string]any)
		if !ok {
			return false
		}
		if _, err := crd.Parse(m); err != nil {
			return false
		}
		n++
	}
	return n > 0
}

// wrapChart builds the package piri wraps around a directly installed
// chart, with the chart already resolved as its one dependency, so the
// rest of the pipeline treats it like any package. There's no lockfile:
// the chart is pinned by the reference that was resolved.
func wrapChart(ch *helmcompat.Chart, src helmcompat.Source, pin helmcompat.Pin, allowNondeterministic bool) (*Node, *lock.File, error) {
	dep := &manifest.HelmDep{Repo: src.Repo, Chart: src.Chart, AllowNondeterministic: allowNondeterministic}
	m := &manifest.Manifest{
		APIVersion: manifest.APIVersion, Kind: manifest.Kind,
		Metadata: manifest.Metadata{Name: ch.Name, Version: ch.Version, Description: ch.Description},
		Spec: manifest.Spec{
			Type: manifest.TypeApplication, AppVersion: ch.AppVersion, Entrypoint: "main.star",
			// A chart decides itself where its objects go.
			MultiNamespace: true,
			Dependencies:   []manifest.Dependency{{Name: ChartAlias, Helm: dep, Version: pin.Version}},
		},
	}
	files := fstest.MapFS{"main.star": &fstest.MapFile{Data: []byte(wrapperMain), Mode: 0o644}}
	pkg := pkgsrc.FromManifest(m, fs.FS(files), "Helm chart "+src.String(), pin.Digest)
	root := &Node{Pkg: pkg, Deps: map[string]*Node{}, Digest: pin.Digest}
	root.setRef(pin.Ref)
	child, err := chartNode(ch, dep, pin)
	if err != nil {
		return nil, nil, err
	}
	child.Alias, child.Path, child.Parent, child.Depth = ChartAlias, ChartAlias, root, 1
	root.Deps[ChartAlias] = child
	root.Aliases = []string{ChartAlias}
	return root, nil, nil
}

// openChartRoot resolves a direct chart reference: an oci:// chart, or a
// chart repository reference (https://charts.example.com/name[:version]).
func (r *Resolver) openChartRoot(ctx context.Context, src helmcompat.Source, constraint string) (*Node, *lock.File, error) {
	f, err := r.Fetcher()
	if err != nil {
		return nil, nil, err
	}
	if constraint == "" {
		constraint = "*" // the highest stable version, as helm does
	}
	ch, pin, err := f.Resolve(ctx, src, constraint)
	if err != nil {
		return nil, nil, err
	}
	if r.Resolved != nil {
		r.Resolved(src.String()+" "+constraint, pin.Ref)
	}
	if err := r.verifyChart(ctx, pin); err != nil {
		return nil, nil, err
	}
	return wrapChart(ch, src, pin, r.AllowNondeterministic)
}

// verifyChart runs the verifier on a chart from an OCI registry.
func (r *Resolver) verifyChart(ctx context.Context, pin helmcompat.Pin) error {
	if r.Verify == nil || !registry.IsRef(pin.Ref) {
		return nil
	}
	pr, err := registry.ParseRef(pin.Ref)
	if err != nil {
		return err
	}
	return r.Verify(ctx, &Node{Ref: pin.Ref, Digest: pin.Digest}, &registry.Package{Ref: pr})
}

// fetchChart resolves a helm: dependency from its lockfile entry.
func (r *Resolver) fetchChart(ctx context.Context, field, path string, d manifest.Dependency, lf *lock.File) (*Node, error) {
	var e *lock.Entry
	if lf != nil {
		e = lf.Packages[path]
	}
	if e == nil {
		return nil, fmt.Errorf("%s: %s has no entry for %q; run piri deps update", field, lock.FileName, path)
	}
	if e.Helm == nil || e.Helm.Repo != d.Helm.Repo || e.Helm.Chart != d.Helm.Chart {
		return nil, fmt.Errorf("%s: %s pins %s to a different chart than piri.yaml declares; run piri deps update", field, lock.FileName, path)
	}
	f, err := r.Fetcher()
	if err != nil {
		return nil, err
	}
	src := helmcompat.Source{Repo: d.Helm.Repo, Chart: d.Helm.Chart}
	ch, err := f.Fetch(ctx, src, e.Version, e.Digest)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", field, err)
	}
	pin := helmcompat.Pin{Version: e.Version, Digest: e.Digest}
	if src.IsOCI() {
		pr, err := registry.ParseRef(src.Ref())
		if err != nil {
			return nil, fmt.Errorf("%s: %v", field, err)
		}
		pin.Ref = pr.WithTag(registry.TagForVersion(e.Version)).WithDigest(e.Digest).String()
	}
	if err := r.verifyChart(ctx, pin); err != nil {
		return nil, fmt.Errorf("%s: %v", field, err)
	}
	return chartNode(ch, d.Helm, pin)
}

// lockChart pins a helm: dependency (piri deps update).
func (r *Resolver) lockChart(ctx context.Context, field, p string, d manifest.Dependency, lf *lock.File) error {
	f, err := r.Fetcher()
	if err != nil {
		return err
	}
	src := helmcompat.Source{Repo: d.Helm.Repo, Chart: d.Helm.Chart}
	ch, pin, err := f.Resolve(ctx, src, d.Version)
	if err != nil {
		return fmt.Errorf("%s: %v", field, err)
	}
	if ch.IsLibrary() {
		return fmt.Errorf("%s: %s is a library chart; library charts can only be used through the charts that depend on them", field, ch.Label())
	}
	if len(ch.MissingDependencies) > 0 {
		return fmt.Errorf("%s: %s declares dependencies that aren't in the archive: %v", field, ch.Label(), ch.MissingDependencies)
	}
	lf.Packages[p] = &lock.Entry{Helm: &manifest.HelmDep{Repo: src.Repo, Chart: src.Chart}, Version: pin.Version, Digest: pin.Digest}
	return nil
}

// wrapLocal wraps a chart directory or .tgz archive given as the root.
func (r *Resolver) wrapLocal(ch *helmcompat.Chart, ref string) (*Node, *lock.File, error) {
	root, lf, err := wrapChart(ch, helmcompat.Source{Chart: ch.Name}, helmcompat.Pin{Version: ch.Version, Digest: ch.Digest}, r.AllowNondeterministic)
	if err != nil {
		return nil, nil, err
	}
	root.Pkg.Source = "Helm chart " + ref
	return root, lf, nil
}

func lastSegment(repo string) string { return path.Base(repo) }
