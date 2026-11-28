package helmcompat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"text/template"

	"helm.sh/helm/v4/pkg/chart/common"
	cutil "helm.sh/helm/v4/pkg/chart/common/util"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/engine"
	releaseutil "helm.sh/helm/v4/pkg/release/v1/util"
	"sigs.k8s.io/yaml"
)

// Input is what a chart is rendered with.
type Input struct {
	ReleaseName string
	Namespace   string
	// Values are the user values; the chart's values.yaml supplies the
	// rest, merged as Helm merges them (null deletes a default).
	Values map[string]any
	// KubeVersion is the target Kubernetes version ("1.37.0").
	KubeVersion string
	// APIVersions are the APIs the target serves ("apps/v1",
	// "apps/v1/Deployment"), for .Capabilities.APIVersions.
	APIVersions []string
	// SkipKubeVersionCheck renders even if Chart.yaml's kubeVersion
	// excludes the target.
	SkipKubeVersionCheck bool
	// AllowNondeterministic keeps the first render when values outside
	// Secrets change between renders, with a warning, instead of failing.
	AllowNondeterministic bool
}

// Hook holds the Helm hook annotations of an object.
type Hook struct {
	// Events are the hook events (pre-install, post-upgrade, test, ...).
	Events []string
	Weight int
	// DeletePolicies are the hook delete policies (hook-succeeded, ...).
	DeletePolicies []string
}

// Object is one rendered object.
type Object struct {
	Data map[string]any
	// Template is the template (or crds/ file) that produced it, as Helm
	// names it ("postgresql/templates/primary/statefulset.yaml").
	Template string
	// Hook is set for objects with a helm.sh/hook annotation.
	Hook *Hook
	// CRD is set for objects from a crds/ directory.
	CRD bool
	// Generated holds the keys of a Secret whose values change from one
	// render to the next (randAlphaNum, genCA, ...), with the values of
	// the first render. They are removed from Data; the applier creates
	// them once and keeps them afterwards (docs/08 "Non-deterministic
	// charts").
	Generated map[string][]byte
}

// Ref is "apiVersion Kind namespace/name".
func (o *Object) Ref() string {
	md, _ := o.Data["metadata"].(map[string]any)
	name, _ := md["name"].(string)
	if ns, _ := md["namespace"].(string); ns != "" {
		name = ns + "/" + name
	}
	return fmt.Sprintf("%v %v", o.Data["kind"], name)
}

// Result is a deterministic render of a chart.
type Result struct {
	Objects []*Object
	// Notes is the chart's rendered NOTES.txt (not its subcharts').
	Notes    string
	Warnings []string
}

// Render renders the chart three times: twice as revision 1 (an install)
// to find values that change between identical renders, and once as
// revision 2 (an upgrade) to find output that depends on the release
// history, which piri doesn't reproduce (docs/08 "How a chart is
// rendered"). Results are memoized in process by chart digest and input.
func (c *Chart) Render(ctx context.Context, in Input) (*Result, error) {
	if c.IsLibrary() {
		return nil, fmt.Errorf("Helm chart %s is a library chart; library charts can only be used through the charts that depend on them", c.Label())
	}
	key, err := cacheKey(c, in)
	if err != nil {
		return nil, err
	}
	if r := resultCache.get(key); r != nil {
		return r, nil
	}
	if !in.SkipKubeVersionCheck && c.KubeVersion != "" {
		if !chartutil.IsCompatibleRange(c.KubeVersion, "v"+strings.TrimPrefix(in.KubeVersion, "v")) {
			return nil, fmt.Errorf("Helm chart %s requires Kubernetes %s, target is %s (use --skip-kube-version-check to override)", c.Label(), c.KubeVersion, in.KubeVersion)
		}
	}
	var a, b, up *raw
	logs, err := withLogs(c.Label(), func() error {
		var err error
		if a, err = c.renderOnce(ctx, in, 1, true); err != nil {
			return err
		}
		if b, err = c.renderOnce(ctx, in, 1, false); err != nil {
			return err
		}
		up, err = c.renderOnce(ctx, in, 2, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	res := &Result{Notes: a.notes, Warnings: append(a.warnings, logs...)}
	if a.lookup {
		res.Warnings = append(res.Warnings, fmt.Sprintf("Helm chart %s calls lookup, which always returns an empty result in piri; if the chart depends on it for more than \"create once\" values, set values or use transforms", c.Label()))
	}
	random, err := nondeterministic(c, a.objects, b.objects, in.AllowNondeterministic, &res.Warnings)
	if err != nil {
		return nil, err
	}
	if w := historyDependence(c, a.objects, up.objects, random); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	res.Objects = a.objects
	resultCache.put(key, res)
	return res.copy(), nil
}

// raw is the output of one render.
type raw struct {
	objects  []*Object
	notes    string
	lookup   bool
	warnings []string
}

func (c *Chart) renderOnce(ctx context.Context, in Input, revision int, first bool) (*raw, error) {
	ch, err := c.load()
	if err != nil {
		return nil, err
	}
	vals := deepCopyMap(in.Values)
	if err := chartutil.ProcessDependencies(ch, vals); err != nil {
		return nil, fmt.Errorf("Helm chart %s: %w", c.Label(), err)
	}
	kv, err := common.ParseKubeVersion("v" + strings.TrimPrefix(in.KubeVersion, "v"))
	if err != nil {
		return nil, err
	}
	caps := &common.Capabilities{KubeVersion: *kv, APIVersions: common.VersionSet(in.APIVersions), HelmVersion: common.DefaultCapabilities.HelmVersion}
	opts := common.ReleaseOptions{Name: in.ReleaseName, Namespace: in.Namespace, Revision: revision, IsInstall: revision == 1, IsUpgrade: revision > 1}
	top, err := cutil.ToRenderValuesWithSchemaValidation(ch, vals, opts, caps, true)
	if err != nil {
		return nil, fmt.Errorf("Helm chart %s: values: %w", c.Label(), err)
	}
	out := &raw{}
	if first {
		coalesced, _ := top["Values"].(common.Values)
		ws, err := validateSchemas(ch, coalesced)
		if err != nil {
			return nil, fmt.Errorf("Helm chart %s: %w", c.Label(), err)
		}
		out.warnings = ws
	}
	var mu sync.Mutex
	e := engine.Engine{CustomTemplateFuncs: template.FuncMap{
		// lookup always returns empty (docs/08), and piri warns about it.
		"lookup": func(string, string, string, string) (map[string]any, error) {
			mu.Lock()
			out.lookup = true
			mu.Unlock()
			return map[string]any{}, nil
		},
	}}
	files, err := e.RenderWithContext(ctx, ch, top)
	if err != nil {
		return nil, fmt.Errorf("Helm chart %s: %w", c.Label(), err)
	}
	notesFile := path.Join(ch.Name(), "templates", "NOTES.txt")
	for k, v := range files {
		if strings.HasSuffix(k, "NOTES.txt") {
			if k == notesFile {
				out.notes = v
			}
			delete(files, k)
		}
	}
	hooks, manifests, err := releaseutil.SortManifests(files, caps.APIVersions, releaseutil.InstallOrder)
	if err != nil {
		return nil, fmt.Errorf("Helm chart %s: %w", c.Label(), err)
	}
	// crds/ directories of the chart and of enabled subcharts, as Helm
	// installs them: not templated.
	for _, crd := range ch.CRDObjects() {
		docs, err := parseDocs(crd.File.Data)
		if err != nil {
			return nil, fmt.Errorf("Helm chart %s: %s: %w", c.Label(), crd.Filename, err)
		}
		for _, d := range docs {
			out.objects = append(out.objects, &Object{Data: d, Template: crd.Filename, CRD: true})
		}
	}
	for _, m := range manifests {
		// Helm writes each manifest into the stream it applies as
		// "<content>\n", which a keep-chomped block scalar (|+) at the
		// end of a document keeps.
		docs, err := parseDocs([]byte(m.Content + "\n"))
		if err != nil {
			return nil, fmt.Errorf("Helm chart %s: %s: %w", c.Label(), m.Name, err)
		}
		for _, d := range docs {
			out.objects = append(out.objects, &Object{Data: d, Template: m.Name})
		}
	}
	for _, h := range hooks {
		docs, err := parseDocs([]byte(h.Manifest))
		if err != nil {
			return nil, fmt.Errorf("Helm chart %s: %s: %w", c.Label(), h.Path, err)
		}
		hk := &Hook{Weight: h.Weight}
		for _, ev := range h.Events {
			hk.Events = append(hk.Events, string(ev))
		}
		for _, p := range h.DeletePolicies {
			hk.DeletePolicies = append(hk.DeletePolicies, string(p))
		}
		for _, d := range docs {
			out.objects = append(out.objects, &Object{Data: d, Template: h.Path, Hook: hk})
		}
	}
	return out, nil
}

// parseDocs parses a YAML stream the way Helm and kubectl do (YAML to JSON
// through sigs.k8s.io/yaml), so values like `on` mean what they mean to
// Helm. Integers become int64.
func parseDocs(data []byte) ([]map[string]any, error) {
	var out []map[string]any
	for _, doc := range splitYAML(string(data)) {
		j, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil {
			return nil, err
		}
		if bytes.Equal(bytes.TrimSpace(j), []byte("null")) {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(j))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("a document is not an object")
		}
		if len(m) == 0 {
			continue
		}
		out = append(out, numbers(m).(map[string]any))
	}
	return out, nil
}

// splitYAML splits a stream at "---" document separators.
func splitYAML(s string) []string {
	var docs []string
	var cur strings.Builder
	for _, line := range strings.SplitAfter(s, "\n") {
		t := strings.TrimRight(line, " \t\r\n")
		if t == "---" || strings.HasPrefix(t, "--- ") {
			docs = append(docs, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteString(line)
	}
	return append(docs, cur.String())
}

func numbers(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = numbers(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = numbers(e)
		}
		return x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	}
	return v
}

// identity keys objects across renders.
func identity(o *Object) string {
	md, _ := o.Data["metadata"].(map[string]any)
	return fmt.Sprintf("%v|%v|%v|%v", o.Data["apiVersion"], o.Data["kind"], md["namespace"], md["name"])
}

type pathKey struct{ obj, path string }

// pair matches the objects of two renders by identity (and occurrence).
func pair(a, b []*Object) (map[*Object]*Object, []string) {
	idx := map[string][]*Object{}
	for _, o := range b {
		k := identity(o)
		idx[k] = append(idx[k], o)
	}
	out := map[*Object]*Object{}
	var unmatched []string
	for _, o := range a {
		k := identity(o)
		if len(idx[k]) == 0 {
			unmatched = append(unmatched, o.Ref())
			continue
		}
		out[o] = idx[k][0]
		idx[k] = idx[k][1:]
	}
	for _, rest := range idx {
		for _, o := range rest {
			unmatched = append(unmatched, o.Ref())
		}
	}
	sort.Strings(unmatched)
	return out, unmatched
}

// nondeterministic compares two identical renders. Secret keys that differ
// become generated keys of the first render's objects; any other
// difference is an error unless allowed (docs/08 "Non-deterministic
// charts"). It returns every differing path.
func nondeterministic(c *Chart, a, b []*Object, allow bool, warnings *[]string) (map[pathKey]bool, error) {
	pairs, unmatched := pair(a, b)
	if len(unmatched) > 0 {
		return nil, fmt.Errorf("Helm chart %s renders objects with different names each time (%s); piri needs stable names", c.Label(), strings.Join(limit(unmatched, 5), ", "))
	}
	random := map[pathKey]bool{}
	var other []string
	for _, oa := range a {
		ob := pairs[oa]
		var paths [][]string
		diffPaths(oa.Data, ob.Data, nil, &paths)
		secret := oa.Data["kind"] == "Secret" && oa.Data["apiVersion"] == "v1"
		for _, p := range paths {
			random[pathKey{identity(oa), displayPath(p)}] = true
			if secret && len(p) == 2 && (p[0] == "data" || p[0] == "stringData") {
				if err := generate(oa, p[0], p[1]); err != nil {
					return nil, fmt.Errorf("Helm chart %s: %s: %v", c.Label(), oa.Ref(), err)
				}
				continue
			}
			other = append(other, oa.Ref()+" "+displayPath(p))
		}
	}
	if len(other) == 0 {
		return random, nil
	}
	sort.Strings(other)
	if !allow {
		return nil, fmt.Errorf("Helm chart %s renders different values each time outside Secret data: %s; set the values the chart generates (for example passwords or certificates), or set helm.allowNondeterministic: true on the dependency to keep the first render",
			c.Label(), strings.Join(limit(other, 5), ", "))
	}
	*warnings = append(*warnings, fmt.Sprintf("Helm chart %s renders different values each time (%s); keeping the first render (allowNondeterministic), so they change on every apply", c.Label(), strings.Join(limit(other, 5), ", ")))
	return random, nil
}

// generate turns data.<key> or stringData.<key> of a Secret into a
// generated key, keeping the value of this render out of the object.
func generate(o *Object, field, key string) error {
	m, _ := o.Data[field].(map[string]any)
	v, ok := m[key]
	if !ok {
		// Present in the other render only; the key appears randomly.
		return fmt.Errorf("key %s.%s is rendered only some of the time", field, key)
	}
	s, _ := v.(string)
	val := []byte(s)
	if field == "data" {
		d, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return fmt.Errorf("data.%s is not base64: %v", key, err)
		}
		val = d
	}
	delete(m, key)
	if o.Generated == nil {
		o.Generated = map[string][]byte{}
	}
	o.Generated[key] = val
	return nil
}

// historyDependence reports output that differs between a revision 1
// install and a revision 2 upgrade render, beyond random values.
func historyDependence(c *Chart, install, upgrade []*Object, random map[pathKey]bool) string {
	pairs, unmatched := pair(install, upgrade)
	var found []string
	found = append(found, unmatched...)
	for _, oa := range install {
		ob, ok := pairs[oa]
		if !ok {
			continue
		}
		var paths [][]string
		diffPaths(oa.Data, ob.Data, nil, &paths)
		for _, p := range paths {
			dp := displayPath(p)
			if random[pathKey{identity(oa), dp}] || generatedPath(oa, p) {
				continue
			}
			found = append(found, oa.Ref()+" "+dp)
		}
	}
	if len(found) == 0 {
		return ""
	}
	sort.Strings(found)
	return fmt.Sprintf("Helm chart %s renders differently on upgrade (%s): its output depends on .Release.Revision or .Release.IsUpgrade, and piri always renders revision 1 as an install", c.Label(), strings.Join(limit(found, 5), ", "))
}

func generatedPath(o *Object, p []string) bool {
	if len(p) != 2 || (p[0] != "data" && p[0] != "stringData") {
		return false
	}
	_, ok := o.Generated[p[1]]
	return ok
}

// diffPaths collects the paths of differing leaves. Lists of different
// lengths differ as a whole.
func diffPaths(a, b any, p []string, out *[][]string) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			*out = append(*out, clonePath(p))
			return
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			va, oka := x[k]
			vb, okb := y[k]
			if oka != okb {
				*out = append(*out, append(clonePath(p), k))
				continue
			}
			diffPaths(va, vb, append(p, k), out)
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			*out = append(*out, clonePath(p))
			return
		}
		for i := range x {
			diffPaths(x[i], y[i], append(p, fmt.Sprintf("[%d]", i)), out)
		}
	default:
		if fmt.Sprint(a) != fmt.Sprint(b) || fmt.Sprintf("%T", a) != fmt.Sprintf("%T", b) {
			*out = append(*out, clonePath(p))
		}
	}
}

func clonePath(p []string) []string { return append([]string(nil), p...) }

func displayPath(p []string) string {
	var b strings.Builder
	for _, s := range p {
		switch {
		case strings.HasPrefix(s, "["):
			b.WriteString(s)
		case strings.ContainsAny(s, "./[]") || s == "":
			fmt.Fprintf(&b, "[%q]", s)
		default:
			b.WriteString("." + s)
		}
	}
	if b.Len() == 0 {
		return "."
	}
	return b.String()
}

func limit(xs []string, n int) []string {
	if len(xs) <= n {
		return xs
	}
	return append(append([]string(nil), xs[:n]...), fmt.Sprintf("and %d more", len(xs)-n))
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return deepCopy(m).(map[string]any)
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

func (r *Result) copy() *Result {
	out := &Result{Notes: r.Notes, Warnings: append([]string(nil), r.Warnings...)}
	for _, o := range r.Objects {
		c := *o
		c.Data = deepCopyMap(o.Data)
		if o.Generated != nil {
			c.Generated = map[string][]byte{}
			for k, v := range o.Generated {
				c.Generated[k] = append([]byte(nil), v...)
			}
		}
		out.Objects = append(out.Objects, &c)
	}
	return out
}

// resultCache memoizes renders in process, by chart digest and input
// (docs/08: "Results are cached by (chart digest, values, profile)"). It
// isn't kept on disk, since results hold generated Secret values.
var resultCache = &lru{max: 32}

type lru struct {
	mu    sync.Mutex
	max   int
	keys  []string
	items map[string]*Result
}

func (l *lru) get(k string) *Result {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.items[k]
	if r == nil {
		return nil
	}
	return r.copy()
}

func (l *lru) put(k string, r *Result) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.items == nil {
		l.items = map[string]*Result{}
	}
	if _, ok := l.items[k]; !ok {
		l.keys = append(l.keys, k)
		if len(l.keys) > l.max {
			delete(l.items, l.keys[0])
			l.keys = l.keys[1:]
		}
	}
	l.items[k] = r.copy()
}

func cacheKey(c *Chart, in Input) (string, error) {
	apis := append([]string(nil), in.APIVersions...)
	sort.Strings(apis)
	in.APIVersions = apis
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// encoding/json sorts map keys, so the key is canonical.
	if err := enc.Encode(struct {
		Digest string
		In     Input
	}{c.Digest, in}); err != nil {
		return "", fmt.Errorf("Helm chart %s: values: %v", c.Label(), err)
	}
	return buf.String(), nil
}
