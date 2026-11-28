package apply

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/release"
)

// Operator runs operations on one release and records them as revisions.
type Operator struct {
	Config
	Store *release.Store
	// Out receives the plan and progress.
	Out io.Writer
	// Confirm asks whether to apply a plan (nil: yes).
	Confirm func(*Plan) (bool, error)
	// Timeout is the default per-phase timeout (apply.timeout).
	Timeout time.Duration
	// Atomic rolls back on failure (apply.atomic).
	Atomic     bool
	HistoryMax int
	LockTTL    time.Duration
	// LockHolder overrides the lock identity (tests).
	LockHolder string
}

// ErrAborted is returned when the user declines the plan.
var ErrAborted = errors.New("aborted")

// ErrPlanProblems is returned when the plan has blocking problems.
var ErrPlanProblems = errors.New("the plan has problems")

// DryRun modes of apply.
const (
	DryRunNone   = ""
	DryRunClient = "client"
	DryRunServer = "server"
)

// ApplyOptions control Apply.
type ApplyOptions struct {
	DryRun          string
	RequireNew      bool
	RequireExisting bool
}

// Outcome is the result of an operation.
type Outcome struct {
	Plan     *Plan
	Revision *release.Revision
	// NoChanges is set when the release was up to date and nothing was
	// recorded.
	NoChanges bool
	// RolledBack is the revision an atomic rollback recorded.
	RolledBack *release.Revision
}

func (o *Operator) printf(format string, args ...any) {
	if o.Out != nil {
		fmt.Fprintf(o.Out, format, args...)
	}
}

func (o *Operator) lock(ctx context.Context) (*release.Lock, error) {
	return release.Acquire(ctx, o.Client.Core, o.Namespace, o.Release, release.LockOptions{TTL: o.LockTTL, Holder: o.LockHolder})
}

// recover marks a pending revision left by an operation that ended without
// finishing as failed (docs/07 "Locking"). The caller holds the lock.
func (o *Operator) recover(ctx context.Context, revs []*release.Revision) error {
	last := release.Latest(revs)
	if last == nil || !last.Status.Pending() {
		return nil
	}
	now := time.Now().UTC()
	o.printf("revision %d was left %s by an interrupted operation; marking it failed\n", last.Revision, last.Status)
	last.Status = release.StatusFailed
	last.FinishedAt = &now
	if last.Error == nil {
		last.Error = &release.Error{Message: "interrupted: the operation ended without finishing (process killed or lock lost)"}
	}
	return o.Store.Update(ctx, last)
}

// clusterInventory is what the release may have in the cluster: the latest
// deployed revision's inventory, plus objects of later failed attempts.
func clusterInventory(revs []*release.Revision) ([]release.Entry, *release.Revision) {
	dep := release.LatestWith(revs, release.StatusDeployed)
	var out []release.Entry
	seen := map[string]bool{}
	add := func(r *release.Revision) {
		for _, e := range r.Inventory {
			if !seen[e.Key()] {
				seen[e.Key()] = true
				out = append(out, e)
			}
		}
	}
	start := 0
	if dep != nil {
		add(dep)
		for i, r := range revs {
			if r.Revision == dep.Revision {
				start = i + 1
			}
		}
	} else {
		// No deployed revision: everything since the last uninstall.
		for i, r := range revs {
			if r.Status == release.StatusUninstalled {
				start = i + 1
			}
		}
	}
	for _, r := range revs[start:] {
		if r.Status == release.StatusFailed {
			add(r)
		}
	}
	return out, dep
}

func nextRevision(revs []*release.Revision) int {
	if l := release.Latest(revs); l != nil {
		return l.Revision + 1
	}
	return 1
}

// Diff plans an apply without changing anything (piri diff). It takes no lock.
func (o *Operator) Diff(ctx context.Context, d *Desired) (*Plan, error) {
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	inv, dep := clusterInventory(revs)
	op := release.OpUpgrade
	if dep == nil {
		op = release.OpInstall
	}
	plan, err := o.Plan(ctx, PlanInput{Desired: d, Operation: op, Revision: nextRevision(revs), Previous: inv, Server: true})
	if err != nil {
		return nil, err
	}
	plan.UpToDate = o.upToDate(plan, dep, d)
	return plan, nil
}

// Apply installs or upgrades the release to the desired state.
func (o *Operator) Apply(ctx context.Context, d *Desired, ao ApplyOptions) (*Outcome, error) {
	if ao.DryRun != DryRunNone {
		return o.dryRun(ctx, d, ao)
	}
	// The lock lives in the release namespace, so it must exist first.
	if err := o.ensureNamespace(ctx, d); err != nil {
		return nil, err
	}
	lk, err := o.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Unlock(context.WithoutCancel(ctx))
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	if err := o.recover(ctx, revs); err != nil {
		return nil, err
	}
	inv, dep := clusterInventory(revs)
	op := release.OpUpgrade
	if dep == nil {
		op = release.OpInstall
	}
	if err := checkRequire(op, ao, o.Release); err != nil {
		return nil, err
	}
	plan, err := o.Plan(ctx, PlanInput{Desired: d, Operation: op, Revision: nextRevision(revs), Previous: inv, Server: true})
	if err != nil {
		return nil, err
	}
	out := &Outcome{Plan: plan}
	upToDate := o.upToDate(plan, dep, d)
	if !upToDate {
		o.PrintPlan(o.Out, plan, d)
	}
	if probs := plan.Problems(&o.Config); len(probs) > 0 {
		return out, problemsError(probs)
	}
	if upToDate {
		o.printf("no changes: release %s is up to date (revision %d); phases don't run again for an unchanged render\n", o.Release, dep.Revision)
		out.NoChanges = true
		out.Revision = dep
		return out, nil
	}
	if o.Confirm != nil {
		ok, err := o.Confirm(plan)
		if err != nil {
			return out, err
		}
		if !ok {
			return out, ErrAborted
		}
	}
	rev, execErr := o.execute(ctx, lk, plan, d, op, 0)
	out.Revision = rev
	if execErr == nil {
		return out, nil
	}
	if o.Atomic && ctx.Err() == nil {
		rb, rerr := o.atomicRecover(ctx, lk, dep)
		out.RolledBack = rb
		if rerr != nil {
			return out, fmt.Errorf("%w\natomic rollback failed: %v", execErr, rerr)
		}
	}
	return out, execErr
}

// ensureNamespace creates a missing release namespace before the lock is
// taken: from the release's own Namespace object if it renders one (so
// it's owned by the release), else bare with --create-namespace.
func (o *Operator) ensureNamespace(ctx context.Context, d *Desired) error {
	ok, err := o.namespaceExists(ctx, o.Namespace)
	if err != nil || ok {
		return err
	}
	for _, obj := range d.Objects {
		if obj.U.GetAPIVersion() == "v1" && obj.U.GetKind() == "Namespace" && obj.U.GetName() == o.Namespace {
			ri, _, err := o.Client.Resource("v1", "Namespace", "")
			if err != nil {
				return err
			}
			if _, err := ri.Apply(ctx, o.Namespace, obj.U, metav1.ApplyOptions{FieldManager: FieldManager}); err != nil {
				return fmt.Errorf("creating namespace %s: %w", o.Namespace, err)
			}
			o.printf("created namespace %s (rendered by the release)\n", o.Namespace)
			return nil
		}
	}
	if !o.CreateNamespace {
		return fmt.Errorf("namespace %q not found; pass --create-namespace to create it", o.Namespace)
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: o.Namespace}}
	if _, err := o.Client.Core.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating namespace %s: %w", o.Namespace, err)
	}
	o.printf("created namespace %s (--create-namespace; not part of the release)\n", o.Namespace)
	return nil
}

// upToDate reports whether the deployed revision already is the desired
// state: no persistent changes and the same render, package and values.
// Applying it again would be a no-op (CHANGELOG M3, choice 11).
func (o *Operator) upToDate(plan *Plan, dep *release.Revision, d *Desired) bool {
	return dep != nil && !plan.PersistentChanges() && len(plan.Problems(&o.Config)) == 0 &&
		dep.RenderDigest == d.RenderDigest && dep.Package.Digest == d.Package.Digest && string(dep.Values) == string(d.Values)
}

func checkRequire(op string, ao ApplyOptions, name string) error {
	if ao.RequireNew && op != release.OpInstall {
		return fmt.Errorf("release %s already exists (--require-new)", name)
	}
	if ao.RequireExisting && op == release.OpInstall {
		return fmt.Errorf("release %s doesn't exist (--require-existing)", name)
	}
	return nil
}

type problemList []string

func (p problemList) Error() string {
	s := "the plan can't be applied:"
	for _, x := range p {
		s += "\n  - " + x
	}
	return s
}
func (p problemList) Unwrap() error { return ErrPlanProblems }

func problemsError(p []string) error { return problemList(p) }

func (o *Operator) dryRun(ctx context.Context, d *Desired, ao ApplyOptions) (*Outcome, error) {
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	inv, dep := clusterInventory(revs)
	op := release.OpUpgrade
	if dep == nil {
		op = release.OpInstall
	}
	if err := checkRequire(op, ao, o.Release); err != nil {
		return nil, err
	}
	in := PlanInput{Desired: d, Operation: op, Revision: nextRevision(revs), Previous: inv, Server: ao.DryRun == DryRunServer}
	if !in.Server && dep != nil {
		if in.PreviousManifest, err = ParseManifest(dep.Manifest); err != nil {
			return nil, err
		}
	}
	plan, err := o.Plan(ctx, in)
	if err != nil {
		return nil, err
	}
	o.PrintPlan(o.Out, plan, d)
	o.printf("dry run (%s): nothing was changed\n", ao.DryRun)
	out := &Outcome{Plan: plan}
	if probs := plan.Problems(&o.Config); len(probs) > 0 {
		return out, problemsError(probs)
	}
	return out, nil
}

// execute records a pending revision, runs the plan and records the
// outcome. The caller holds the lock.
func (o *Operator) execute(ctx context.Context, lk *release.Lock, plan *Plan, d *Desired, op string, rollbackOf int) (*release.Revision, error) {
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	inv, _ := clusterInventory(revs)
	rev := &release.Revision{
		Name: o.Release, Namespace: o.Namespace, Revision: nextRevision(revs), Status: release.PendingStatus(op), Operation: op,
		RollbackOf: rollbackOf, Package: d.Package, Values: d.Values, Sensitive: d.Sensitive, Transforms: d.Transforms, Policy: d.Policy,
		Profile: d.Profile, PiriVersion: version.Version, RenderDigest: d.RenderDigest, Manifest: d.Manifest, Phases: d.Phases,
		Notes: d.Notes, StartedAt: time.Now().UTC(), HistoryMax: o.historyMax(revs),
	}
	rev.Inventory = newInventory(plan, d, inv)
	if len(rev.Values) == 0 {
		rev.Values = []byte("{}")
	}
	plan.Revision = rev.Revision
	if err := o.Store.Create(ctx, rev); err != nil {
		return nil, err
	}
	ex, execErr := o.Execute(ctx, plan, ExecOptions{Timeout: o.Timeout, Out: o.Out, Check: lk.Err})
	// Record the outcome even if ctx was cancelled (Ctrl-C).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	now := time.Now().UTC()
	rev.FinishedAt = &now
	rev.PhaseResults, rev.Warnings = ex.Results, ex.Warnings
	if execErr != nil {
		rev.Status = release.StatusFailed
		rev.Error = &release.Error{Message: execErr.Error()}
		var pe *PhaseError
		if errors.As(execErr, &pe) {
			rev.Error.Phase, rev.Error.Message = pe.Phase, pe.Err.Error()
		}
		if err := o.Store.Update(wctx, rev); err != nil {
			return rev, fmt.Errorf("%w (recording the failure also failed: %v)", execErr, err)
		}
		o.printf("revision %d failed\n", rev.Revision)
		return rev, execErr
	}
	rev.Status = release.StatusDeployed
	if err := o.Store.Update(wctx, rev); err != nil {
		return rev, err
	}
	for _, r := range revs {
		if r.Status == release.StatusDeployed && r.Revision != rev.Revision {
			r.Status = release.StatusSuperseded
			if err := o.Store.Update(wctx, r); err != nil {
				return rev, err
			}
		}
	}
	if err := o.Store.TrimHistory(wctx, o.Release, rev.HistoryMax); err != nil {
		return rev, fmt.Errorf("trimming history: %w", err)
	}
	o.printf("revision %d deployed (%s)\n", rev.Revision, op)
	return rev, nil
}

// historyMax is --history-max (or history.max), else the limit the latest
// revision recorded, so a rollback keeps a Release file's history.max.
func (o *Operator) historyMax(revs []*release.Revision) int {
	if o.HistoryMax > 0 {
		return o.HistoryMax
	}
	if l := release.Latest(revs); l != nil && l.HistoryMax > 0 {
		return l.HistoryMax
	}
	return release.DefaultHistoryMax
}

// newInventory lists what the new revision owns: the persistent objects of
// phases that ran, persistent objects of skipped phases the release
// already had, and ephemeral objects (recorded, never pruned), including
// earlier ones that may still exist.
func newInventory(plan *Plan, d *Desired, prev []release.Entry) []release.Entry {
	had := map[string]release.Entry{}
	for _, e := range prev {
		had[e.Key()] = e
	}
	var out []release.Entry
	seen := map[string]bool{}
	for _, ph := range plan.Phases {
		for _, it := range ph.Items {
			_, existed := had[it.Obj.Key()]
			if !ph.Runs && !existed {
				continue
			}
			out = append(out, entry(it.Obj, ph.Info.Ephemeral()))
			seen[it.Obj.Key()] = true
		}
	}
	for _, e := range prev {
		if e.Ephemeral && !seen[e.Key()] {
			out = append(out, e)
			seen[e.Key()] = true
		}
	}
	return out
}

// atomicRecover undoes a failed operation (docs/07 "Failure"): a rollback
// to the previous deployed revision, or, for a failed install, deleting
// what the install created.
func (o *Operator) atomicRecover(ctx context.Context, lk *release.Lock, dep *release.Revision) (*release.Revision, error) {
	if dep == nil {
		o.printf("atomic: the install failed; deleting its objects\n")
		revs, err := o.Store.History(ctx, o.Release)
		if err != nil {
			return nil, err
		}
		inv, _ := clusterInventory(revs)
		return nil, o.deleteInventory(ctx, inv, true)
	}
	o.printf("atomic: rolling back to revision %d\n", dep.Revision)
	d, err := FromRevision(dep)
	if err != nil {
		return nil, err
	}
	return o.rollbackLocked(ctx, lk, d, dep.Revision)
}

// RollbackOptions control Rollback.
type RollbackOptions struct {
	// Rerender produces the desired state of a revision by rendering its
	// stored inputs again (--rerender); nil uses the stored manifest.
	Rerender func(*release.Revision) (*Desired, error)
}

// Rollback restores a revision (0: the previous deployed one) as a new
// revision, from its stored manifest (docs/07 "Rollback").
func (o *Operator) Rollback(ctx context.Context, revision int, ro RollbackOptions) (*Outcome, error) {
	lk, err := o.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Unlock(context.WithoutCancel(ctx))
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	if len(revs) == 0 {
		return nil, fmt.Errorf("release %s not found in namespace %s", o.Release, o.Namespace)
	}
	if err := o.recover(ctx, revs); err != nil {
		return nil, err
	}
	target, err := rollbackTarget(revs, revision)
	if err != nil {
		return nil, err
	}
	var d *Desired
	if ro.Rerender != nil {
		d, err = ro.Rerender(target)
	} else {
		d, err = FromRevision(target)
	}
	if err != nil {
		return nil, err
	}
	rev, err := o.rollbackLocked(ctx, lk, d, target.Revision)
	return &Outcome{Revision: rev}, err
}

func rollbackTarget(revs []*release.Revision, revision int) (*release.Revision, error) {
	if revision > 0 {
		for _, r := range revs {
			if r.Revision == revision {
				if r.Status == release.StatusUninstalled {
					return nil, fmt.Errorf("revision %d records an uninstall and can't be restored", revision)
				}
				return r, nil
			}
		}
		return nil, fmt.Errorf("revision %d not found (see piri history)", revision)
	}
	cur := release.LatestWith(revs, release.StatusDeployed)
	for i := len(revs) - 1; i >= 0; i-- {
		r := revs[i]
		if cur != nil && r.Revision >= cur.Revision {
			continue
		}
		if r.Status == release.StatusSuperseded || r.Status == release.StatusDeployed {
			return r, nil
		}
	}
	return nil, fmt.Errorf("no previous deployed revision to roll back to; name one (see piri history)")
}

func (o *Operator) rollbackLocked(ctx context.Context, lk *release.Lock, d *Desired, from int) (*release.Revision, error) {
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	inv, _ := clusterInventory(revs)
	plan, err := o.Plan(ctx, PlanInput{Desired: d, Operation: release.OpRollback, Revision: nextRevision(revs), Previous: inv, Server: true})
	if err != nil {
		return nil, err
	}
	o.PrintPlan(o.Out, plan, d)
	if probs := plan.Problems(&o.Config); len(probs) > 0 {
		return nil, problemsError(probs)
	}
	if o.Confirm != nil {
		ok, err := o.Confirm(plan)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrAborted
		}
	}
	return o.execute(ctx, lk, plan, d, release.OpRollback, from)
}

// UninstallOptions control Uninstall (docs/07 "Uninstall").
type UninstallOptions struct {
	KeepHistory bool
	// Wait waits for the deleted objects to be gone.
	Wait bool
}

// Uninstall runs the uninstall phases, deletes the release's objects and
// its history.
func (o *Operator) Uninstall(ctx context.Context, uo UninstallOptions) (*Outcome, error) {
	lk, err := o.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Unlock(context.WithoutCancel(ctx))
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, err
	}
	if len(revs) == 0 {
		return nil, fmt.Errorf("release %s not found in namespace %s", o.Release, o.Namespace)
	}
	if err := o.recover(ctx, revs); err != nil {
		return nil, err
	}
	inv, dep := clusterInventory(revs)
	last := release.Latest(revs)
	if last.Status == release.StatusUninstalled {
		return nil, fmt.Errorf("release %s is already uninstalled (its history was kept); piri apply installs it again", o.Release)
	}
	mark := last
	if dep != nil {
		mark = dep
	}
	mark.Status = release.StatusUninstalling
	if err := o.Store.Update(ctx, mark); err != nil {
		return nil, err
	}
	out := &Outcome{Revision: mark}
	fail := func(phase string, err error) (*Outcome, error) {
		now := time.Now().UTC()
		mark.Status, mark.FinishedAt = release.StatusFailed, &now
		mark.Error = &release.Error{Message: err.Error(), Phase: phase}
		_ = o.Store.Update(context.WithoutCancel(ctx), mark)
		return out, &PhaseError{Phase: phase, Err: err}
	}

	// 1. Phases that run on uninstall, from the stored manifest.
	if dep != nil {
		d, err := FromRevision(dep)
		if err != nil {
			return nil, err
		}
		var run bool
		for _, ph := range d.Phases {
			run = run || ph.Runs(release.OpUninstall)
		}
		if run {
			plan, err := o.Plan(ctx, PlanInput{Desired: d, Operation: release.OpUninstall, Server: true})
			if err != nil {
				return fail("uninstall", err)
			}
			plan.Prune = nil
			if probs := plan.Problems(&o.Config); len(probs) > 0 {
				return fail("uninstall", problemsError(probs))
			}
			if _, err := o.Execute(ctx, plan, ExecOptions{Timeout: o.Timeout, Out: o.Out, Check: lk.Err}); err != nil {
				var pe *PhaseError
				if errors.As(err, &pe) {
					return fail(pe.Phase, pe.Err)
				}
				return fail("uninstall", err)
			}
			// Objects of uninstall phases are deleted below too.
			for _, ph := range plan.Phases {
				if ph.Runs {
					for _, it := range ph.Items {
						inv = append(inv, entry(it.Obj, true))
					}
				}
			}
		}
	}

	// 2-4. Delete persistent objects in reverse wave order, then ephemeral ones.
	if err := o.deleteInventory(ctx, inv, uo.Wait); err != nil {
		return fail("delete", err)
	}

	// 5. History.
	wctx := context.WithoutCancel(ctx)
	if uo.KeepHistory {
		now := time.Now().UTC()
		mark.Status, mark.FinishedAt, mark.Error = release.StatusUninstalled, &now, nil
		if err := o.Store.Update(wctx, mark); err != nil {
			return out, err
		}
		o.printf("release %s uninstalled; history kept\n", o.Release)
		return out, nil
	}
	for _, r := range revs {
		if err := o.Store.Delete(wctx, o.Release, r.Revision); err != nil {
			return out, err
		}
	}
	o.printf("release %s uninstalled\n", o.Release)
	return out, nil
}

// deleteInventory deletes a release's objects: persistent ones in reverse
// wave order, then ephemeral ones, keeping objects keepReason protects.
func (o *Operator) deleteInventory(ctx context.Context, inv []release.Entry, wait bool) error {
	seen := map[string]bool{}
	var pers, eph []release.Entry
	for _, e := range inv {
		if seen[e.Key()] {
			continue
		}
		seen[e.Key()] = true
		if e.Ephemeral {
			eph = append(eph, e)
		} else {
			pers = append(pers, e)
		}
	}
	sort.SliceStable(pers, func(i, j int) bool { return pruneLess(pers[i], pers[j]) })
	sort.SliceStable(eph, func(i, j int) bool { return pruneLess(eph[i], eph[j]) })
	prop := metav1.DeletePropagationBackground
	if o.CascadeForeground {
		prop = metav1.DeletePropagationForeground
	}
	var deleted []*unstructured.Unstructured
	for _, e := range append(pers, eph...) {
		ri, _, err := o.Client.Resource(e.APIVersion(), e.Kind, e.Namespace)
		if err != nil {
			continue // the kind is gone
		}
		live, err := ri.Get(ctx, e.Name, metav1.GetOptions{})
		if err != nil {
			continue
		}
		if why := o.keepReason(live, false); why != "" {
			o.printf("keeping %s (%s)\n", e, why)
			continue
		}
		if err := o.deleteObject(ctx, live, prop); err != nil {
			return fmt.Errorf("deleting %s: %w", e, err)
		}
		o.printf("deleted %s\n", e)
		deleted = append(deleted, live)
	}
	if wait && len(deleted) > 0 {
		t := o.Timeout
		if t <= 0 {
			t = 5 * time.Minute
		}
		return o.waitGone(ctx, deleted, t)
	}
	return nil
}

// Drift compares the live state with the stored manifest of the deployed
// revision (piri status --drift).
func (o *Operator) Drift(ctx context.Context) (*Plan, *release.Revision, error) {
	revs, err := o.Store.History(ctx, o.Release)
	if err != nil {
		return nil, nil, err
	}
	dep := release.LatestWith(revs, release.StatusDeployed)
	if dep == nil {
		return nil, nil, fmt.Errorf("release %s has no deployed revision", o.Release)
	}
	d, err := FromRevision(dep)
	if err != nil {
		return nil, nil, err
	}
	// Plan every object, as if every phase ran.
	phases := make([]release.PhaseInfo, len(d.Phases))
	for i, ph := range d.Phases {
		ph.When = []string{release.OpUpgrade}
		phases[i] = ph
	}
	d.Phases = phases
	plan, err := o.Plan(ctx, PlanInput{Desired: d, Operation: release.OpUpgrade, Server: true})
	if err != nil {
		return nil, nil, err
	}
	plan.Prune = nil
	return plan, dep, nil
}
