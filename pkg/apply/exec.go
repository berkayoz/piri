package apply

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"piri.dev/piri/pkg/release"
	"piri.dev/piri/pkg/render"
)

// PhaseError is an operation failure in a phase ("prune" for pruning).
type PhaseError struct {
	Phase string
	Err   error
}

func (e *PhaseError) Error() string { return fmt.Sprintf("phase %s: %v", e.Phase, e.Err) }
func (e *PhaseError) Unwrap() error { return e.Err }

// Execution is the outcome of running a plan.
type Execution struct {
	Results  []release.PhaseResult
	Warnings []string
}

// ExecOptions control Execute.
type ExecOptions struct {
	// Timeout is the default per-phase wait timeout (apply.timeout).
	Timeout time.Duration
	Out     io.Writer
	// Check is called between steps; an error aborts (a lost lock).
	Check func() error
}

func (o *ExecOptions) printf(format string, args ...any) {
	if o.Out != nil {
		fmt.Fprintf(o.Out, format, args...)
	}
}

// Execute applies a plan: phases in order, each in waves, then waits,
// cleanup and finally pruning (docs/07 "Apply" to "Pruning").
func (c *Config) Execute(ctx context.Context, p *Plan, o ExecOptions) (*Execution, error) {
	ex := &Execution{}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Minute
	}
	if p.CreateNamespace {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.Namespace}}
		if _, err := c.Client.Core.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return ex, &PhaseError{Phase: "namespace", Err: err}
		}
		o.printf("created namespace %s\n", c.Namespace)
	}
	for _, ph := range p.Phases {
		if !ph.Runs {
			if len(ph.Items) > 0 {
				ex.Results = append(ex.Results, release.PhaseResult{Name: ph.Info.Name, Status: "skipped", Message: "not run on " + p.Operation})
			}
			continue
		}
		if len(ph.Items) == 0 {
			continue
		}
		if o.Check != nil {
			if err := o.Check(); err != nil {
				return ex, &PhaseError{Phase: ph.Info.Name, Err: err}
			}
		}
		err := c.runPhase(ctx, ph, o)
		switch {
		case err == nil:
			ex.Results = append(ex.Results, release.PhaseResult{Name: ph.Info.Name, Status: "succeeded"})
		case ph.Info.OnFailure == "continue" && ctx.Err() == nil:
			msg := fmt.Sprintf("phase %s failed (on_failure = continue): %v", ph.Info.Name, err)
			o.printf("warning: %s\n", msg)
			ex.Warnings = append(ex.Warnings, msg)
			ex.Results = append(ex.Results, release.PhaseResult{Name: ph.Info.Name, Status: "continued", Message: err.Error()})
		default:
			ex.Results = append(ex.Results, release.PhaseResult{Name: ph.Info.Name, Status: "failed", Message: err.Error()})
			return ex, &PhaseError{Phase: ph.Info.Name, Err: err}
		}
	}
	if err := c.prune(ctx, p, o); err != nil {
		return ex, &PhaseError{Phase: "prune", Err: err}
	}
	return ex, nil
}

func phaseTimeout(info release.PhaseInfo, def time.Duration) time.Duration {
	if info.Timeout != "" {
		if d, err := time.ParseDuration(info.Timeout); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func (c *Config) runPhase(ctx context.Context, ph *PhasePlan, o ExecOptions) error {
	timeout := phaseTimeout(ph.Info, o.Timeout)
	o.printf("phase %s: applying %d objects\n", ph.Info.Name, len(ph.Items))

	// Ephemeral objects and immutable replacements are deleted first.
	var gone []*unstructured.Unstructured
	for _, it := range ph.Items {
		if it.Live == nil || (it.Action != ActionRecreate && !(it.Action == ActionReplace && c.ReplaceImmutable)) {
			continue
		}
		if it.Action == ActionReplace {
			o.printf("  replacing %s (immutable fields changed)\n", it.Obj.Ref())
		}
		if err := c.deleteObject(ctx, it.Live, metav1.DeletePropagationBackground); err != nil {
			return fmt.Errorf("deleting %s: %w", it.Obj.Ref(), err)
		}
		gone = append(gone, it.Live)
	}
	if len(gone) > 0 {
		if err := c.waitGone(ctx, gone, timeout); err != nil {
			return err
		}
	}

	// Waves by weight (Helm hook weights, docs/08), then by kind (docs/07).
	type waveKey struct{ weight, wave int }
	waves := map[waveKey][]*Item{}
	for _, it := range ph.Items {
		w := waveKey{it.Obj.Weight(), it.Obj.Wave()}
		waves[w] = append(waves[w], it)
	}
	var order []waveKey
	for w := range waves {
		order = append(order, w)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].weight != order[j].weight {
			return order[i].weight < order[j].weight
		}
		return order[i].wave < order[j].wave
	})
	var applied []*unstructured.Unstructured
	established := map[string]bool{} // CRDs already waited for
	for _, w := range order {
		items := waves[w]
		res, err := c.applyWave(ctx, items)
		if err != nil {
			return err
		}
		applied = append(applied, res...)
		if w.wave == 0 {
			// CRDs must be established before their kinds are applied.
			var crds []*unstructured.Unstructured
			for _, u := range res {
				if u.GetKind() == "CustomResourceDefinition" {
					crds = append(crds, u)
				}
			}
			if len(crds) > 0 {
				if err := c.waitFor(ctx, ph.Info.Name, crds, "ready", timeout, o.Out); err != nil {
					return err
				}
				for _, u := range crds {
					established[ref(u)] = true
				}
				c.Client.ResetMapping()
			}
		}
	}

	// The established CRDs are ready; waiting for them again would only
	// repeat their progress line.
	var wait []*unstructured.Unstructured
	for _, u := range applied {
		if !established[ref(u)] {
			wait = append(wait, u)
		}
	}
	err := c.waitFor(ctx, ph.Info.Name, wait, ph.Info.Wait, timeout, o.Out)
	if ph.Info.Cleanup == "always" || (ph.Info.Cleanup == "on_success" && err == nil) {
		for _, u := range applied {
			if derr := c.deleteObject(ctx, u, metav1.DeletePropagationBackground); derr != nil && err == nil {
				err = fmt.Errorf("cleanup of %s: %w", ref(u), derr)
			}
		}
		if err == nil {
			o.printf("phase %s: cleaned up %d objects\n", ph.Info.Name, len(applied))
		}
	}
	return err
}

// applyWave server-side applies a wave's objects in parallel.
func (c *Config) applyWave(ctx context.Context, items []*Item) ([]*unstructured.Unstructured, error) {
	out := make([]*unstructured.Unstructured, len(items))
	errs := make([]error, len(items))
	sem := make(chan struct{}, c.concurrency())
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, it *Item) {
			defer func() { <-sem; wg.Done() }()
			out[i], errs[i] = c.applyItem(ctx, it)
		}(i, it)
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Config) applyItem(ctx context.Context, it *Item) (*unstructured.Unstructured, error) {
	u := it.Obj.U
	ri, _, err := c.Client.Resource(u.GetAPIVersion(), u.GetKind(), u.GetNamespace())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", it.Obj.Ref(), err)
	}
	force := c.ForceConflicts || (it.Adopt && c.Adopt)
	if _, err := generateSecretKeys(ctx, ri, it.Obj); err != nil {
		return nil, fmt.Errorf("%s: %w", it.Obj.Ref(), err)
	}
	live, err := ri.Apply(ctx, u.GetName(), u, metav1.ApplyOptions{FieldManager: FieldManager, Force: force})
	if err != nil && apierrors.IsInvalid(err) && isImmutable(err) && c.ReplaceImmutable {
		// Found at apply time (client-side plans don't dry-run).
		if cur, gerr := ri.Get(ctx, u.GetName(), metav1.GetOptions{}); gerr == nil {
			if derr := c.deleteObject(ctx, cur, metav1.DeletePropagationBackground); derr != nil {
				return nil, fmt.Errorf("%s: replacing: %w", it.Obj.Ref(), derr)
			}
			if werr := c.waitGone(ctx, []*unstructured.Unstructured{cur}, 2*time.Minute); werr != nil {
				return nil, werr
			}
			live, err = ri.Apply(ctx, u.GetName(), u, metav1.ApplyOptions{FieldManager: FieldManager, Force: force})
		}
	}
	if err != nil {
		return nil, describeApplyError(it, err)
	}
	return live, nil
}

// describeApplyError names conflicting fields and immutable fields.
func describeApplyError(it *Item, err error) error {
	probe := &Item{Obj: it.Obj, Live: &unstructured.Unstructured{}}
	(&Config{}).classify(probe, err)
	switch {
	case len(probe.Conflicts) > 0:
		var fs []string
		for _, cf := range probe.Conflicts {
			fs = append(fs, fmt.Sprintf("%s (owned by %q)", cf.Field, cf.Manager))
		}
		return fmt.Errorf("%s: conflicts with other field managers: %s; --force-conflicts takes ownership", it.Obj.Ref(), strings.Join(fs, ", "))
	case len(probe.Immutable) > 0:
		return fmt.Errorf("%s: the change touches immutable fields: %s; --replace-immutable deletes and recreates the object", it.Obj.Ref(), strings.Join(probe.Immutable, "; "))
	}
	return fmt.Errorf("%s: %w", it.Obj.Ref(), err)
}

func (c *Config) deleteObject(ctx context.Context, u *unstructured.Unstructured, prop metav1.DeletionPropagation) error {
	ri, _, err := c.Client.Resource(u.GetAPIVersion(), u.GetKind(), u.GetNamespace())
	if err != nil {
		return err
	}
	opts := metav1.DeleteOptions{PropagationPolicy: &prop}
	if uid := u.GetUID(); uid != "" {
		opts.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	err = ri.Delete(ctx, u.GetName(), opts)
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil // gone, or replaced by someone else
	}
	return err
}

func (c *Config) prune(ctx context.Context, p *Plan, o ExecOptions) error {
	prop := metav1.DeletePropagationBackground
	if c.CascadeForeground {
		prop = metav1.DeletePropagationForeground
	}
	var deleted []*unstructured.Unstructured
	for _, pi := range p.Prune {
		if pi.Skip != "" {
			o.printf("prune: keeping %s (%s)\n", pi.Entry, pi.Skip)
			continue
		}
		if err := c.deleteObject(ctx, pi.Live, prop); err != nil {
			return fmt.Errorf("deleting %s: %w", pi.Entry, err)
		}
		o.printf("prune: deleted %s\n", pi.Entry)
		deleted = append(deleted, pi.Live)
	}
	if c.CascadeForeground && len(deleted) > 0 {
		return c.waitGone(ctx, deleted, o.Timeout)
	}
	return nil
}

func waveOfEntry(e release.Entry) int { return render.WaveOf(e.APIVersion(), e.Kind) }
