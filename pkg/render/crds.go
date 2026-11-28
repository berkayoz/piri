package render

import (
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/values"
)

// installCRDs adds the CRDs a package lists in spec.crds.install to its
// crds phase (docs/03, docs/06 "Flatten"). Their scopes are registered
// with the profile for the whole tree before evaluation.
func installCRDs(sc *eval.Scope, phases *[]*Phase) {
	var phase *Phase
	for _, c := range sc.CRDs {
		if !c.Install {
			continue
		}
		if phase == nil {
			for _, p := range *phases {
				if p.Name == eval.PhaseCRDs {
					phase = p
				}
			}
			if phase == nil {
				d := eval.DefaultPhase(eval.PhaseCRDs, eval.OrderCRDs)
				phase = &Phase{Name: d.Name, Order: d.Order, When: d.When, Wait: d.Wait, Timeout: d.Timeout, Cleanup: d.Cleanup, OnFailure: d.OnFailure}
				*phases = append(*phases, phase)
			}
		}
		pkg := ""
		if !sc.IsRoot() {
			pkg = sc.Label
		}
		phase.Objects = append(phase.Objects, &Object{Data: values.DeepCopy(c.Object).(map[string]any), Phase: phase.Name, Package: pkg, Source: c.Source()})
	}
}
