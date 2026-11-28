package apply

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/cli-utils/pkg/kstatus/status"

	"piri.dev/piri/pkg/release"
)

// PollInterval is how often waits poll object status.
var PollInterval = 2 * time.Second

// waitObj is an object a phase waits for.
type waitObj struct {
	u *unstructured.Unstructured
}

// objStatus is one object's readiness.
type objStatus struct {
	ref     string
	short   string // Kind/name
	ready   bool
	failed  bool
	message string
}

// waitFor polls until every object is ready ("ready": kstatus Current;
// "complete": Jobs succeeded, Pods succeeded, everything else Current),
// an object fails, or the timeout passes (docs/07 "Waiting").
func (c *Config) waitFor(ctx context.Context, phase string, objs []*unstructured.Unstructured, mode string, timeout time.Duration, out io.Writer) error {
	var todo []*unstructured.Unstructured
	for _, u := range objs {
		if u.GetAnnotations()[AnnotationWait] == "false" {
			continue
		}
		todo = append(todo, u)
	}
	if mode == "none" || len(todo) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		sts := c.statuses(ctx, todo, mode)
		ready, pending := 0, []string{}
		for _, s := range sts {
			if s.failed {
				return fmt.Errorf("%s failed: %s", s.ref, s.message)
			}
			if s.ready {
				ready++
				continue
			}
			msg := s.short
			if s.message != "" {
				msg += " " + s.message
			}
			pending = append(pending, msg)
		}
		word := "ready"
		if mode == "complete" {
			word = "complete"
		}
		line := fmt.Sprintf("phase %s  [%d/%d %s]", phase, ready, len(sts), word)
		if len(pending) > 0 {
			line += "  " + strings.Join(pending, " · ")
		}
		if line != last && out != nil {
			fmt.Fprintln(out, line)
			last = line
		}
		if ready == len(sts) {
			return nil
		}
		select {
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return fmt.Errorf("timed out after %s; not %s: %s", timeout, word, strings.Join(pending, "; "))
			}
			return ctx.Err()
		case <-time.After(PollInterval):
		}
	}
}

func (c *Config) statuses(ctx context.Context, objs []*unstructured.Unstructured, mode string) []objStatus {
	out := make([]objStatus, len(objs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, c.concurrency())
	for i, u := range objs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, u *unstructured.Unstructured) {
			defer func() { <-sem; wg.Done() }()
			out[i] = c.status(ctx, u, mode)
		}(i, u)
	}
	wg.Wait()
	sort.SliceStable(out, func(i, j int) bool { return out[i].ref < out[j].ref })
	return out
}

func (c *Config) status(ctx context.Context, u *unstructured.Unstructured, mode string) objStatus {
	s := objStatus{ref: ref(u), short: u.GetKind() + "/" + u.GetName()}
	ri, _, err := c.Client.Resource(ctx, u.GetAPIVersion(), u.GetKind(), u.GetNamespace())
	if err != nil {
		s.message = err.Error()
		return s
	}
	live, err := ri.Get(ctx, u.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		s.message = "not found"
		return s
	}
	if err != nil {
		s.message = err.Error()
		return s
	}
	res, err := status.Compute(live)
	if err != nil {
		s.message = err.Error()
		return s
	}
	s.message = res.Message
	switch res.Status {
	case status.CurrentStatus:
		s.ready = true
		if mode == "complete" {
			s.ready = completed(live)
		}
	case status.FailedStatus:
		s.failed = true
	}
	if s.ready {
		s.message = ""
	}
	return s
}

// completed is the extra "complete" condition for Jobs and Pods.
func completed(u *unstructured.Unstructured) bool {
	switch {
	case u.GetKind() == "Job" && u.GroupVersionKind().Group == "batch":
		conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
		for _, c := range conds {
			m, _ := c.(map[string]any)
			if m["type"] == "Complete" && m["status"] == "True" {
				return true
			}
		}
		return false
	case u.GetKind() == "Pod" && u.GetAPIVersion() == "v1":
		p, _, _ := unstructured.NestedString(u.Object, "status", "phase")
		return p == "Succeeded"
	}
	return true
}

// waitGone polls until every object is deleted (or recreated under a new
// UID by someone else).
func (c *Config) waitGone(ctx context.Context, objs []*unstructured.Unstructured, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		var left []string
		for _, u := range objs {
			ri, _, err := c.Client.Resource(ctx, u.GetAPIVersion(), u.GetKind(), u.GetNamespace())
			if err != nil {
				continue
			}
			live, err := ri.Get(ctx, u.GetName(), metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err == nil && u.GetUID() != "" && live.GetUID() != u.GetUID() {
				continue
			}
			left = append(left, ref(u))
		}
		if len(left) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return fmt.Errorf("timed out after %s waiting for deletion of %s", timeout, strings.Join(left, ", "))
			}
			return ctx.Err()
		case <-time.After(PollInterval / 2):
		}
	}
}

// ObjectStatus is the readiness of one object of a release.
type ObjectStatus struct {
	Ref     string
	Ready   bool
	Failed  bool
	Missing bool
	Message string
}

// Readiness reports the kstatus readiness of inventory objects (piri status).
func (c *Config) Readiness(ctx context.Context, entries []release.Entry) []ObjectStatus {
	objs := make([]*unstructured.Unstructured, len(entries))
	for i, e := range entries {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion(e.APIVersion())
		u.SetKind(e.Kind)
		u.SetNamespace(e.Namespace)
		u.SetName(e.Name)
		objs[i] = u
	}
	var out []ObjectStatus
	for _, s := range c.statuses(ctx, objs, "ready") {
		out = append(out, ObjectStatus{Ref: s.ref, Ready: s.ready, Failed: s.failed, Missing: s.message == "not found", Message: s.message})
	}
	return out
}
