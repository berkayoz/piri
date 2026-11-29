package apply

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"piri.dev/piri/internal/textdiff"
	"piri.dev/piri/pkg/kube"
	"piri.dev/piri/pkg/release"
)

// Config holds what planning and applying need, and the apply options
// (docs/09 "piri apply" flags).
type Config struct {
	Client    *kube.Client
	Release   string
	Namespace string

	ForceConflicts   bool
	Adopt            bool
	ReplaceImmutable bool
	CreateNamespace  bool
	// NoPrune disables pruning (--no-prune, apply.prune: false).
	NoPrune           bool
	PruneCRDs         bool
	PruneNamespaces   bool
	CascadeForeground bool
	// ShowSecrets shows Secret values in diffs.
	ShowSecrets bool
	// Concurrency bounds parallel requests within a wave (default 10).
	Concurrency int
}

func (c *Config) concurrency() int {
	if c.Concurrency <= 0 {
		return 10
	}
	return c.Concurrency
}

// Action is what happens to an object.
type Action string

const (
	ActionCreate    Action = "create"
	ActionUpdate    Action = "update"
	ActionUnchanged Action = "unchanged"
	// ActionReplace deletes and recreates an object whose change touches
	// immutable fields (--replace-immutable).
	ActionReplace Action = "replace"
	// ActionRecreate deletes and recreates an ephemeral object.
	ActionRecreate Action = "recreate"
)

// Conflict is a field owned by another field manager.
type Conflict struct {
	Field   string
	Manager string
	Message string
}

// Item is the plan for one object.
type Item struct {
	Obj    *Obj
	Action Action
	Live   *unstructured.Unstructured
	// DryRun is what the server would store (nil if no dry-run ran).
	DryRun    *unstructured.Unstructured
	Diff      string
	Conflicts []Conflict
	// Immutable lists the immutable-field errors of the change.
	Immutable []string
	// Adopt is set when the object exists but isn't this release's.
	Adopt  bool
	Owner  string // the live object's release, if another release's
	Err    error
	Notes  []string
	Ephem  bool
	genNew []string // generated keys missing from the live Secret
}

// PhasePlan is the plan of one phase.
type PhasePlan struct {
	Info  release.PhaseInfo
	Runs  bool
	Items []*Item
}

// PruneItem is an object of the previous inventory that is no longer
// rendered.
type PruneItem struct {
	Entry release.Entry
	Live  *unstructured.Unstructured
	// Skip says why the object is kept ("" if it's deleted).
	Skip string
}

// Plan is the outcome of planning an operation.
type Plan struct {
	Release, Namespace string
	Operation          string
	Revision           int
	Package            release.Package
	// Server is false for client-side plans (--dry-run=client), which
	// compare with the previous revision instead of a server dry-run.
	Server bool
	// CreateNamespace is set when the release namespace will be created.
	CreateNamespace bool
	Phases          []*PhasePlan
	Prune           []*PruneItem
	Warnings        []string
	// UpToDate is set (by Operator.Diff) when applying would be a no-op:
	// the deployed revision has the same render and nothing persistent
	// changes.
	UpToDate bool
}

// Items returns the items of the phases that run.
func (p *Plan) Items() []*Item {
	var out []*Item
	for _, ph := range p.Phases {
		if ph.Runs {
			out = append(out, ph.Items...)
		}
	}
	return out
}

// HasChanges reports whether applying the plan changes the cluster.
func (p *Plan) HasChanges() bool {
	if p.CreateNamespace {
		return true
	}
	for _, it := range p.Items() {
		if it.Action != ActionUnchanged || len(it.genNew) > 0 {
			return true
		}
	}
	for _, pr := range p.Prune {
		if pr.Skip == "" {
			return true
		}
	}
	return false
}

// PersistentChanges reports whether applying the plan changes persistent
// state: it ignores the recreation of ephemeral objects, which happens
// whenever their phase runs.
func (p *Plan) PersistentChanges() bool {
	if p.CreateNamespace {
		return true
	}
	for _, it := range p.Items() {
		if it.Ephem && it.Action == ActionRecreate {
			continue
		}
		if it.Action != ActionUnchanged || len(it.genNew) > 0 {
			return true
		}
	}
	return p.PruneCount() > 0
}

// Problems are the plan's blocking errors.
func (p *Plan) Problems(c *Config) []string {
	var out []string
	for _, it := range p.Items() {
		r := it.Obj.Ref()
		if it.Err != nil {
			out = append(out, fmt.Sprintf("%s: %v", r, it.Err))
		}
		if len(it.Conflicts) > 0 && !c.ForceConflicts && !it.Adopt {
			var fs []string
			for _, cf := range it.Conflicts {
				fs = append(fs, fmt.Sprintf("%s (owned by %q)", cf.Field, cf.Manager))
			}
			msg := fmt.Sprintf("%s: conflicts with other field managers: %s; --force-conflicts takes ownership", r, strings.Join(fs, ", "))
			for _, cf := range it.Conflicts {
				if cf.Field == ".spec.replicas" {
					msg += "\n  hint: an autoscaler probably owns .spec.replicas; the package should omit replicas when autoscaling is enabled"
					break
				}
			}
			out = append(out, msg)
		}
		if len(it.Immutable) > 0 && !c.ReplaceImmutable {
			out = append(out, fmt.Sprintf("%s: the change touches immutable fields: %s; --replace-immutable deletes and recreates the object", r, strings.Join(it.Immutable, "; ")))
		}
		if it.Adopt && !c.Adopt {
			who := "isn't managed by this release"
			if it.Owner != "" {
				who = "belongs to release " + it.Owner
			}
			out = append(out, fmt.Sprintf("%s already exists and %s; --adopt takes it over", r, who))
		}
	}
	return out
}

// Counts summarizes the plan.
func (p *Plan) Counts() map[Action]int {
	n := map[Action]int{}
	for _, it := range p.Items() {
		n[it.Action]++
	}
	return n
}

// PruneCount is the number of objects pruning deletes.
func (p *Plan) PruneCount() int {
	n := 0
	for _, pr := range p.Prune {
		if pr.Skip == "" {
			n++
		}
	}
	return n
}

// PlanInput describes the operation to plan.
type PlanInput struct {
	Desired   *Desired
	Operation string
	Revision  int
	// Previous is the inventory the release has in the cluster (for
	// pruning and client-side diffs); PreviousManifest the matching objects.
	Previous         []release.Entry
	PreviousManifest []*unstructured.Unstructured
	// Server runs server-side dry-runs (the default); false plans from
	// the previous revision only (--dry-run=client).
	Server bool
}

// Plan computes what an operation would do (docs/07 "Plan & diff").
func (c *Config) Plan(ctx context.Context, in PlanInput) (*Plan, error) {
	d := in.Desired
	p := &Plan{Release: c.Release, Namespace: c.Namespace, Operation: in.Operation, Revision: in.Revision, Package: d.Package, Server: in.Server}

	nsExists, err := c.namespaceExists(ctx, c.Namespace)
	if err != nil {
		return nil, err
	}
	renderedNS := map[string]bool{}
	for _, o := range d.Objects {
		if o.U.GetAPIVersion() == "v1" && o.U.GetKind() == "Namespace" {
			renderedNS[o.U.GetName()] = true
		}
	}
	if !nsExists {
		switch {
		case c.CreateNamespace:
			p.CreateNamespace = true
		case renderedNS[c.Namespace]:
		case in.Operation == release.OpUninstall:
		default:
			return nil, fmt.Errorf("namespace %q not found; pass --create-namespace to create it", c.Namespace)
		}
	}
	missingNS := map[string]bool{}
	if !nsExists {
		missingNS[c.Namespace] = true
	}
	renderedCRDs := map[string]bool{}
	for _, o := range d.Objects {
		if o.U.GetKind() == "CustomResourceDefinition" {
			if g, _, _ := unstructured.NestedString(o.U.Object, "spec", "group"); g != "" {
				k, _, _ := unstructured.NestedString(o.U.Object, "spec", "names", "kind")
				renderedCRDs[g+"/"+k] = true
			}
		}
	}
	prevObjs := map[string]*unstructured.Unstructured{}
	for _, u := range in.PreviousManifest {
		gvk := u.GroupVersionKind()
		prevObjs[release.Key(gvk.Group, gvk.Kind, u.GetNamespace(), u.GetName())] = u
	}

	byPhase := map[string]*PhasePlan{}
	for _, ph := range d.Phases {
		pp := &PhasePlan{Info: ph, Runs: ph.Runs(in.Operation)}
		byPhase[ph.Name] = pp
		p.Phases = append(p.Phases, pp)
	}
	var all []*Item
	for _, o := range d.Objects {
		pp := byPhase[o.Phase]
		it := &Item{Obj: o, Ephem: pp.Info.Ephemeral()}
		pp.Items = append(pp.Items, it)
		if pp.Runs {
			all = append(all, it)
		}
	}
	sem := make(chan struct{}, c.concurrency())
	var wg sync.WaitGroup
	for _, it := range all {
		wg.Add(1)
		sem <- struct{}{}
		go func(it *Item) {
			defer func() { <-sem; wg.Done() }()
			ns := it.Obj.U.GetNamespace()
			nsMissing := ns != "" && missingNS[ns]
			c.planItem(ctx, it, in, prevObjs, nsMissing, renderedCRDs, d)
		}(it)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Objects in other namespaces the release renders a Namespace for may
	// fail their dry-run with "namespace not found"; planItem handles it.

	if p.Prune, err = c.planPrune(ctx, d, in.Previous); err != nil {
		return nil, err
	}
	return p, nil
}

func (c *Config) namespaceExists(ctx context.Context, ns string) (bool, error) {
	_, err := c.Client.Core.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if apierrors.IsForbidden(err) {
		return true, nil // can't tell; let the operations report it
	}
	return err == nil, err
}

var conflictManager = regexp.MustCompile(`conflict with "([^"]*)"`)

// ownedByOther returns the release that owns a live object, or "" if it's
// this release's. unmanaged is set for objects without piri labels.
func (c *Config) ownedByOther(live *unstructured.Unstructured) (owner string, other bool) {
	rel := live.GetLabels()[LabelRelease]
	ns := live.GetAnnotations()[AnnotationReleaseNS]
	if rel == c.Release && ns == c.Namespace {
		return "", false
	}
	if rel == "" {
		return "", true
	}
	if ns == "" {
		return rel, true
	}
	return ns + "/" + rel, true
}

func (c *Config) planItem(ctx context.Context, it *Item, in PlanInput, prev map[string]*unstructured.Unstructured, nsMissing bool, renderedCRDs map[string]bool, d *Desired) {
	u := it.Obj.U
	ri, _, err := c.Client.Resource(u.GetAPIVersion(), u.GetKind(), u.GetNamespace())
	if err != nil {
		gv := u.GroupVersionKind()
		if kube.IsNoMatch(err) && renderedCRDs[gv.Group+"/"+gv.Kind] {
			it.Action = ActionCreate
			it.Notes = append(it.Notes, "no server dry-run: its CRD is installed by this release")
			c.noteGenerated(it, nil)
			return
		}
		it.Err = err
		return
	}
	if !nsMissing {
		live, err := ri.Get(ctx, u.GetName(), metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			it.Err = fmt.Errorf("reading the live object: %w", err)
			return
		default:
			it.Live = live
		}
	}
	if it.Live != nil {
		if owner, other := c.ownedByOther(it.Live); other {
			it.Adopt, it.Owner = true, owner
		}
	}
	c.noteGenerated(it, it.Live)
	if it.Ephem {
		if it.Live != nil {
			it.Action = ActionRecreate
		} else {
			it.Action = ActionCreate
		}
		return
	}
	if !in.Server {
		c.clientDiff(it, prev, d)
		return
	}
	if nsMissing {
		it.Action = ActionCreate
		it.Notes = append(it.Notes, "no server dry-run: the namespace doesn't exist yet")
		return
	}
	force := c.ForceConflicts || (it.Adopt && c.Adopt)
	// Keys apply generates first, so typed Secrets validate.
	u = withGeneratedPlaceholders(u, it.genNew)
	dry, err := ri.Apply(ctx, u.GetName(), u, metav1.ApplyOptions{FieldManager: FieldManager, Force: force, DryRun: []string{metav1.DryRunAll}})
	if err != nil {
		c.classify(it, err)
		if len(it.Conflicts) == 0 || it.Err != nil {
			return
		}
		// Show the change too: dry-run again, taking ownership.
		if dry, err = ri.Apply(ctx, u.GetName(), u, metav1.ApplyOptions{FieldManager: FieldManager, Force: true, DryRun: []string{metav1.DryRunAll}}); err != nil {
			return
		}
	}
	it.DryRun = dry
	if it.Live == nil {
		it.Action = ActionCreate
		return
	}
	a, b := cleanForDiff(it.Live), cleanForDiff(dry)
	if u.GetKind() == "Secret" && u.GetAPIVersion() == "v1" && !c.ShowSecrets {
		maskSecrets(a, b)
	}
	ya, yb := d.mask(canonicalYAML(a)), d.mask(canonicalYAML(b))
	if ya == yb && len(it.Conflicts) == 0 {
		it.Action = ActionUnchanged
		return
	}
	it.Action = ActionUpdate
	it.Diff = diffBody(textdiff.Unified("live", "planned", ya, yb))
}

// clientDiff compares with the previous revision's object.
func (c *Config) clientDiff(it *Item, prev map[string]*unstructured.Unstructured, d *Desired) {
	if it.Live == nil {
		it.Action = ActionCreate
		return
	}
	old := prev[it.Obj.Key()]
	if old == nil {
		it.Action = ActionUpdate
		it.Notes = append(it.Notes, "exists, but not in the previous revision")
		return
	}
	a, b := old.DeepCopy(), it.Obj.U.DeepCopy()
	if it.Obj.U.GetKind() == "Secret" && !c.ShowSecrets {
		maskSecrets(a.Object, b.Object)
	}
	ya, yb := d.mask(canonicalYAML(a.Object)), d.mask(canonicalYAML(b.Object))
	if ya == yb {
		it.Action = ActionUnchanged
		return
	}
	it.Action = ActionUpdate
	it.Diff = diffBody(textdiff.Unified("previous", "planned", ya, yb))
}

// diffBody drops the ---/+++ header lines of a unified diff.
func diffBody(s string) string {
	lines := strings.SplitN(s, "\n", 3)
	if len(lines) == 3 {
		return lines[2]
	}
	return s
}

func (c *Config) classify(it *Item, err error) {
	var st apierrors.APIStatus
	if s, ok := err.(apierrors.APIStatus); ok {
		st = s
	}
	switch {
	case apierrors.IsConflict(err) && st != nil && st.Status().Details != nil:
		for _, cause := range st.Status().Details.Causes {
			if cause.Type != metav1.CauseTypeFieldManagerConflict {
				continue
			}
			cf := Conflict{Field: cause.Field, Message: cause.Message}
			if m := conflictManager.FindStringSubmatch(cause.Message); m != nil {
				cf.Manager = m[1]
			}
			it.Conflicts = append(it.Conflicts, cf)
		}
		if len(it.Conflicts) == 0 {
			it.Err = err
		}
		it.Action = ActionUpdate
	case apierrors.IsInvalid(err) && it.Live != nil && isImmutable(err):
		it.Immutable = immutableFields(err)
		it.Action = ActionReplace
	case apierrors.IsNotFound(err) && strings.Contains(err.Error(), "namespaces"):
		// The object's namespace is rendered by this release.
		it.Action = ActionCreate
		it.Notes = append(it.Notes, "no server dry-run: the namespace doesn't exist yet")
	default:
		it.Err = fmt.Errorf("server dry-run: %w", err)
	}
}

var immutableRE = regexp.MustCompile(`(?i)immutable|may not change once set|updates to [a-z]+ spec for fields other than|cannot be changed|is forbidden: updates to`)

func isImmutable(err error) bool {
	if s, ok := err.(apierrors.APIStatus); ok && s.Status().Details != nil {
		for _, c := range s.Status().Details.Causes {
			if immutableRE.MatchString(c.Message) {
				return true
			}
		}
	}
	return immutableRE.MatchString(err.Error())
}

func immutableFields(err error) []string {
	var out []string
	if s, ok := err.(apierrors.APIStatus); ok && s.Status().Details != nil {
		for _, c := range s.Status().Details.Causes {
			if immutableRE.MatchString(c.Message) {
				msg := c.Message
				if c.Field != "" {
					msg = c.Field + ": " + msg
				}
				out = append(out, msg)
			}
		}
	}
	if len(out) == 0 {
		out = append(out, err.Error())
	}
	return out
}

// cleanForDiff strips server-managed fields (docs/07 "Plan & diff").
func cleanForDiff(u *unstructured.Unstructured) map[string]any {
	c := u.DeepCopy().Object
	if md, ok := c["metadata"].(map[string]any); ok {
		for _, k := range []string{"managedFields", "resourceVersion", "generation", "uid", "creationTimestamp"} {
			delete(md, k)
		}
	}
	delete(c, "status")
	return c
}

// maskSecrets replaces Secret values, marking the ones that change.
func maskSecrets(old, cur map[string]any) {
	for _, field := range []string{"data", "stringData"} {
		om, _ := old[field].(map[string]any)
		nm, _ := cur[field].(map[string]any)
		for k, v := range om {
			om[k] = "<masked>"
			if nv, ok := nm[k]; ok {
				if fmt.Sprint(nv) != fmt.Sprint(v) {
					nm[k] = "<masked, changed>"
				} else {
					nm[k] = "<masked>"
				}
			}
		}
		for k, v := range nm {
			if s, ok := v.(string); !ok || !strings.HasPrefix(s, "<masked") {
				nm[k] = "<masked>"
			}
		}
	}
}

// noteGenerated records the keys of a generated Secret that apply will
// create.
func (c *Config) noteGenerated(it *Item, live *unstructured.Unstructured) {
	spec, ok, err := generateSpec(it.Obj.U)
	if !ok {
		return
	}
	if err != nil {
		it.Err = err
		return
	}
	var have map[string]any
	if live != nil {
		have, _, _ = unstructured.NestedMap(live.Object, "data")
	}
	var missing []string
	for k := range spec {
		if _, ok := have[k]; !ok {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	it.genNew = missing
	if len(missing) > 0 {
		it.Notes = append(it.Notes, "<generated> "+strings.Join(missing, ", "))
	}
}

// planPrune computes the prune candidates (docs/07 "Pruning").
func (c *Config) planPrune(ctx context.Context, d *Desired, prev []release.Entry) ([]*PruneItem, error) {
	keep := map[string]bool{}
	for _, o := range d.Objects {
		keep[o.Key()] = true
	}
	var out []*PruneItem
	for _, e := range prev {
		if e.Ephemeral || keep[e.Key()] {
			continue
		}
		pi := &PruneItem{Entry: e}
		ri, _, err := c.Client.Resource(e.APIVersion(), e.Kind, e.Namespace)
		if kube.IsNoMatch(err) {
			continue // the kind is gone, and its objects with it
		}
		if err != nil {
			return nil, err
		}
		live, err := ri.Get(ctx, e.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e, err)
		}
		pi.Live = live
		pi.Skip = c.keepReason(live, true)
		if pi.Skip == "" && c.NoPrune {
			pi.Skip = "pruning is disabled"
		}
		out = append(out, pi)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return pruneLess(out[i].Entry, out[j].Entry)
	})
	return out, nil
}

// pruneLess orders deletions: reverse wave order, then by name.
func pruneLess(a, b release.Entry) bool {
	wa, wb := waveOfEntry(a), waveOfEntry(b)
	if wa != wb {
		return wa > wb
	}
	return a.String() < b.String()
}

// keepReason says why a live object of the release must not be deleted,
// or "" (docs/07 "Pruning", "Uninstall").
func (c *Config) keepReason(live *unstructured.Unstructured, pruning bool) string {
	if owner, other := c.ownedByOther(live); other {
		if owner == "" {
			return "no longer labeled for this release"
		}
		return "now belongs to release " + owner
	}
	if live.GetAnnotations()[AnnotationPrune] == "false" {
		return AnnotationPrune + `: "false"`
	}
	switch {
	case live.GetKind() == "CustomResourceDefinition" && !c.PruneCRDs:
		if pruning {
			return "CRDs are kept (deleting one deletes its objects); --prune-crds deletes it"
		}
		return "CRDs are kept (deleting one deletes its objects); --keep-crds=false deletes it"
	case live.GetKind() == "Namespace" && live.GetAPIVersion() == "v1" && !c.PruneNamespaces:
		if pruning {
			return "Namespaces are kept (deleting one deletes its contents); --prune-namespaces deletes it"
		}
		return "Namespaces are kept (deleting one deletes its contents); --delete-namespaces deletes it"
	}
	return ""
}
