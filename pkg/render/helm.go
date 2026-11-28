package render

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/helmcompat"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/values"
)

// Annotations piri sets on objects rendered from Helm charts (docs/08).
const (
	// AnnotationWeight orders the objects of a phase in sequential waves
	// by weight (Helm's helm.sh/hook-weight), before kind waves.
	AnnotationWeight = "piri.dev/weight"
	// AnnotationPrune "false" keeps an object (Helm's resource-policy: keep).
	AnnotationPrune = "piri.dev/prune"
)

// GenerateFromChart is the piri.dev/generate spec of a Secret key whose
// value the Helm chart generated: the applier creates it once from the
// chart's render and keeps it afterwards.
const GenerateFromChart = "chart"

// renderChart renders a helm: dependency (docs/08 "How a chart is
// rendered") into phases: regular objects in main, CRDs in crds, hooks in
// phases scoped to the dependency.
func (r *renderer) renderChart(dep *eval.Scope, layer *values.Values, rel eval.Release) (*pkgRender, error) {
	ch := dep.Node.Chart
	allow := dep.Node.Helm != nil && dep.Node.Helm.AllowNondeterministic
	vals, _ := values.DeepCopy(layer.Data).(map[string]any)
	out, err := ch.Render(r.req.Context, helmcompat.Input{
		ReleaseName: rel.Name, Namespace: rel.Namespace, Values: vals,
		KubeVersion: r.prof.Version.String(), APIVersions: r.prof.APIs(),
		SkipKubeVersionCheck: r.req.SkipKubeVersionCheck, AllowNondeterministic: allow,
	})
	if err != nil {
		d := diag.New("helm", err.Error())
		d.Notes = append(d.Notes, fmt.Sprintf("in dependency %s (%s)", dep.Node.Path, dep.Label))
		return nil, d
	}
	for _, w := range out.Warnings {
		r.warnOnce("helm", w)
	}
	phases, err := r.chartPhases(dep, out)
	if err != nil {
		return nil, err
	}
	return &pkgRender{phases: phases, notes: out.Notes, schema: schema.Open(), values: vals}, nil
}

// warnOnce records a warning unless an identical one was recorded (a
// chart rendered twice warns once).
func (r *renderer) warnOnce(stage, msg string) {
	for _, w := range r.warnings {
		if w.Stage == stage && w.Message == msg {
			return
		}
	}
	d := diag.New(stage, msg)
	d.Severity = diag.Warning
	r.warnings = append(r.warnings, d)
}

// hookGroup is one phase of hooks.
type hookGroup struct {
	stage   string // "pre", "post", "pre-delete"
	when    []string
	cleanup string
	objects []*Object
}

var hookStages = map[string]struct{ stage, op string }{
	"pre-install":   {"pre", "install"},
	"pre-upgrade":   {"pre", "upgrade"},
	"pre-rollback":  {"pre", "rollback"},
	"post-install":  {"post", "install"},
	"post-upgrade":  {"post", "upgrade"},
	"post-rollback": {"post", "rollback"},
	"pre-delete":    {"pre-delete", "uninstall"},
}

var stageOrder = map[string]int{"pre": -50, "post": 50, "pre-delete": -50}

func (r *renderer) chartPhases(dep *eval.Scope, out *helmcompat.Result) ([]*Phase, error) {
	label := dep.Label
	main := eval.DefaultPhase(eval.PhaseMain, eval.OrderMain)
	crds := eval.DefaultPhase(eval.PhaseCRDs, eval.OrderCRDs)
	mainPh := &Phase{Name: main.Name, Order: main.Order, When: main.When, Wait: main.Wait, Cleanup: main.Cleanup, OnFailure: main.OnFailure}
	crdPh := &Phase{Name: crds.Name, Order: crds.Order, When: crds.When, Wait: crds.Wait, Cleanup: crds.Cleanup, OnFailure: crds.OnFailure}
	groups := map[string]*hookGroup{}
	var failedOnly, postDelete []string

	for _, ho := range out.Objects {
		o := &Object{Data: ho.Data, Package: label, Source: ho.Template, Generated: ho.Generated}
		ann := annotations(o)
		if ho.Data["kind"] == "Secret" && len(ho.Generated) > 0 {
			spec := map[string]any{}
			if raw, ok := ann[AnnotationGenerate].(string); ok {
				_ = json.Unmarshal([]byte(raw), &spec)
			}
			for k := range ho.Generated {
				spec[k] = map[string]any{"from": GenerateFromChart}
			}
			b, _ := json.Marshal(spec) // sorted keys
			ann[AnnotationGenerate] = string(b)
		}
		if ann["helm.sh/resource-policy"] == "keep" {
			ann[AnnotationPrune] = "false"
		}
		if ho.Hook == nil {
			if ho.CRD || (o.Kind() == "CustomResourceDefinition" && o.Group() == "apiextensions.k8s.io") {
				o.Phase = crdPh.Name
				crdPh.Objects = append(crdPh.Objects, o)
			} else {
				o.Phase = mainPh.Name
				mainPh.Objects = append(mainPh.Objects, o)
			}
			continue
		}
		// Hook annotations are removed, so a later helm can't act on them.
		for k := range ann {
			if strings.HasPrefix(k, "helm.sh/hook") {
				delete(ann, k)
			}
		}
		stage := ""
		var when []string
		var ignored []string
		for _, ev := range ho.Hook.Events {
			switch ev {
			case "test":
				continue
			case "post-delete":
				postDelete = append(postDelete, o.Ref())
				continue
			}
			s, ok := hookStages[ev]
			if !ok {
				continue
			}
			if stage == "" {
				stage = s.stage
			}
			if s.stage != stage {
				ignored = append(ignored, ev)
				continue
			}
			when = append(when, s.op)
		}
		if len(ignored) > 0 {
			r.warnOnce("helm", fmt.Sprintf("%s hook %s runs on %s; piri runs it only in its %s phase and ignores %s",
				label, o.Ref(), strings.Join(ho.Hook.Events, ", "), stage, strings.Join(ignored, ", ")))
		}
		if stage == "" {
			continue // test and post-delete hooks are dropped
		}
		sort.Strings(when)
		cleanup := hookCleanup(ho.Hook.DeletePolicies)
		if cleanup == "always" && !contains(ho.Hook.DeletePolicies, "hook-succeeded") {
			failedOnly = append(failedOnly, o.Ref())
		}
		o.Weight = ho.Hook.Weight
		if o.Weight != 0 {
			ann[AnnotationWeight] = strconv.Itoa(o.Weight)
		}
		key := stage + "|" + strings.Join(when, ",") + "|" + cleanup
		g := groups[key]
		if g == nil {
			g = &hookGroup{stage: stage, when: when, cleanup: cleanup}
			groups[key] = g
		}
		g.objects = append(g.objects, o)
	}
	if len(postDelete) > 0 {
		sort.Strings(postDelete)
		r.warnOnce("helm", fmt.Sprintf("%s has post-delete hooks, which piri doesn't support (nothing is left to wait on after deletion); dropped: %s", label, strings.Join(postDelete, ", ")))
	}
	if len(failedOnly) > 0 {
		sort.Strings(failedOnly)
		r.warnOnce("helm", fmt.Sprintf("%s hooks with hook-delete-policy hook-failed are deleted after every run (cleanup = \"always\", the closest match): %s", label, strings.Join(failedOnly, ", ")))
	}

	var phases []*Phase
	if len(crdPh.Objects) > 0 {
		phases = append(phases, crdPh)
	}
	phases = append(phases, mainPh)
	phases = append(phases, hookPhases(dep.Alias(), groups)...)
	return phases, nil
}

// hookPhases names and orders hook groups: "<alias>-pre", "<alias>-post"
// and "<alias>-pre-delete" (docs/08 "Helm hooks → phases"). When a stage
// has hooks with different events or delete policies, each group is its
// own phase, named after its operations (and cleanup).
func hookPhases(alias string, groups map[string]*hookGroup) []*Phase {
	byStage := map[string][]*hookGroup{}
	for _, g := range groups {
		byStage[g.stage] = append(byStage[g.stage], g)
	}
	var out []*Phase
	for _, stage := range []string{"pre", "post", "pre-delete"} {
		gs := byStage[stage]
		sort.Slice(gs, func(i, j int) bool {
			a, b := strings.Join(gs[i].when, ","), strings.Join(gs[j].when, ",")
			if a != b {
				return a < b
			}
			return gs[i].cleanup < gs[j].cleanup
		})
		whenCount := map[string]int{}
		for _, g := range gs {
			whenCount[strings.Join(g.when, ",")]++
		}
		for _, g := range gs {
			name := alias + "-" + stage
			if len(gs) > 1 {
				name += "-" + strings.Join(g.when, "-")
				if whenCount[strings.Join(g.when, ",")] > 1 {
					name += "-" + strings.ReplaceAll(g.cleanup, "_", "-")
				}
			}
			ph := &Phase{Name: name, Order: stageOrder[stage], When: g.when, Wait: "complete", Cleanup: g.cleanup, OnFailure: "abort"}
			for _, o := range g.objects {
				o.Phase = name
			}
			ph.Objects = g.objects
			out = append(out, ph)
		}
	}
	return out
}

// hookCleanup maps helm.sh/hook-delete-policy to a phase cleanup (docs/08).
func hookCleanup(policies []string) string {
	succeeded, failed := contains(policies, "hook-succeeded"), contains(policies, "hook-failed")
	switch {
	case succeeded && failed:
		return "always"
	case succeeded:
		return "on_success"
	case failed:
		return "always" // closest match; warned about
	}
	// before-hook-creation, or no policy (Helm's default).
	return "before_next"
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// annotations returns the object's annotations map, creating it.
func annotations(o *Object) map[string]any {
	md, _ := o.Data["metadata"].(map[string]any)
	if md == nil {
		md = map[string]any{}
		o.Data["metadata"] = md
	}
	ann, _ := md["annotations"].(map[string]any)
	if ann == nil {
		ann = map[string]any{}
		md["annotations"] = ann
	}
	return ann
}
