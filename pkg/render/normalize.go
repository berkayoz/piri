package render

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
)

// Ownership metadata added to every object (docs/06 "Normalize").
const (
	LabelManagedBy      = "app.kubernetes.io/managed-by"
	LabelRelease        = "piri.dev/release"
	AnnotationReleaseNS = "piri.dev/release-namespace"
	AnnotationPhase     = "piri.dev/phase"
	ManagedByValue      = "piri"
)

var dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// waves orders kinds within a phase (docs/07 "Ordering within a phase").
// Unknown kinds (custom resources) go to wave 4.
var waves = map[string]int{
	"apiextensions.k8s.io/CustomResourceDefinition": 0,
	"Namespace":      1,
	"ServiceAccount": 2, "rbac.authorization.k8s.io/Role": 2, "rbac.authorization.k8s.io/ClusterRole": 2,
	"rbac.authorization.k8s.io/RoleBinding": 2, "rbac.authorization.k8s.io/ClusterRoleBinding": 2,
	"scheduling.k8s.io/PriorityClass": 2, "storage.k8s.io/StorageClass": 2, "ResourceQuota": 2, "LimitRange": 2,
	"networking.k8s.io/NetworkPolicy": 2,
	"ConfigMap":                       3, "Secret": 3, "PersistentVolume": 3, "PersistentVolumeClaim": 3,
	"Service":         4,
	"apps/Deployment": 5, "apps/StatefulSet": 5, "apps/DaemonSet": 5, "apps/ReplicaSet": 5, "Pod": 5,
	"batch/Job": 5, "batch/CronJob": 5,
	"networking.k8s.io/Ingress": 6, "autoscaling/HorizontalPodAutoscaler": 6, "policy/PodDisruptionBudget": 6,
	"apiregistration.k8s.io/APIService":                             6,
	"admissionregistration.k8s.io/MutatingWebhookConfiguration":     7,
	"admissionregistration.k8s.io/ValidatingWebhookConfiguration":   7,
	"admissionregistration.k8s.io/ValidatingAdmissionPolicy":        7,
	"admissionregistration.k8s.io/ValidatingAdmissionPolicyBinding": 7,
}

// Wave returns the apply wave of an object.
func Wave(o *Object) int {
	if w, ok := waves[o.GroupKind()]; ok {
		return w
	}
	return 4
}

// locator maps a Starlark position to a location and its source line.
type locator func(syntax.Position, string) (diag.Location, string)

func normalize(res *Result, prof *profile.Profile, crds *crd.Set, strictKinds bool, locate locator) ([]*diag.Diagnostic, error) {
	var warnings []*diag.Diagnostic
	var errs diag.List
	report := func(o *Object, sev diag.Severity, msg string) *diag.Diagnostic {
		d := diag.New("normalize", msg)
		d.Severity = sev
		if o != nil && o.Pos.IsValid() {
			d.Location, d.Excerpt = locate(o.Pos, d.Message)
		} else if o != nil && o.Origin() != "" {
			d.Origin = o.Origin()
		}
		if sev == diag.Warning {
			warnings = append(warnings, d)
		} else {
			errs = append(errs, d)
		}
		return d
	}
	vd := &typed.Validator{Bundle: prof.Bundle, CheckRequired: true}
	seen := map[string]*Object{}

	// CRDs in the output give their kinds a scope (a Helm chart's
	// templates may render CRDs together with their custom resources).
	for _, ph := range res.Phases {
		for _, o := range ph.Objects {
			if o.Kind() != "CustomResourceDefinition" || o.Group() != "apiextensions.k8s.io" {
				continue
			}
			c, err := crd.Parse(o.Data)
			if err != nil {
				continue // reported by validation below
			}
			for _, v := range c.Versions {
				av := c.Group + "/" + v.Name
				if _, known := prof.Scope(av, c.Kind); !known {
					prof.AddScope(av, c.Kind, c.Namespaced)
				}
			}
		}
	}

	for _, ph := range res.Phases {
		for _, o := range ph.Objects {
			where := o.Ref()
			md, ok := o.Data["metadata"].(map[string]any)
			if !ok {
				md = map[string]any{}
				o.Data["metadata"] = md
			}
			name, _ := md["name"].(string)
			if name == "" {
				report(o, diag.Error, where+": metadata.name is required")
				continue
			}
			if o.Group() == "rbac.authorization.k8s.io" {
				// RBAC names are path segments, so "system:metrics-server" is valid.
				if name == "." || name == ".." || strings.ContainsAny(name, "/%") {
					report(o, diag.Error, fmt.Sprintf("%s: metadata.name %q is not a valid path segment name (no \"/\" or \"%%\", not \".\" or \"..\")", where, name))
				}
			} else if len(name) > 253 || !dnsSubdomain.MatchString(name) {
				report(o, diag.Error, fmt.Sprintf("%s: metadata.name %q is not a valid DNS subdomain name", where, name))
			}

			// 1. Namespace.
			namespaced, known := prof.Scope(o.APIVersion(), o.Kind())
			switch {
			case !known:
				msg := fmt.Sprintf("%s: unknown kind %s %s for Kubernetes %s; it is not validated and its namespace is not defaulted",
					where, o.APIVersion(), o.Kind(), prof.Minor())
				if strictKinds {
					report(o, diag.Error, msg)
				} else {
					report(o, diag.Warning, msg)
				}
			case namespaced:
				if ns, _ := md["namespace"].(string); ns == "" {
					md["namespace"] = res.Release.Namespace
				}
			default:
				if _, set := md["namespace"]; set {
					report(o, diag.Error, fmt.Sprintf("%s: %s is cluster-scoped and must not set metadata.namespace", where, o.Kind()))
				}
			}

			// 2. Ownership metadata.
			labels, _ := md["labels"].(map[string]any)
			if labels == nil {
				labels = map[string]any{}
				md["labels"] = labels
			}
			labels[LabelManagedBy] = ManagedByValue
			labels[LabelRelease] = res.Release.Name
			ann, _ := md["annotations"].(map[string]any)
			if ann == nil {
				ann = map[string]any{}
				md["annotations"] = ann
			}
			ann[AnnotationReleaseNS] = res.Release.Namespace
			ann[AnnotationPhase] = ph.Name

			// 3+4. Typing and required fields.
			if def := lookupDef(prof, crds, o); def != nil {
				o.Typed = true
				for _, err := range vd.ValidateObject(def, o.Data, o.Kind()+"/"+name) {
					report(o, diag.Error, err.Error())
				}
			}

			// 5. Duplicates.
			key := o.GroupKind() + " " + o.Namespace() + "/" + name
			if prev, dup := seen[key]; dup {
				report(o, diag.Error, fmt.Sprintf("duplicate object %s: rendered at %s and %s",
					o.Ref(), orUnknown(prev.Origin()), orUnknown(o.Origin())))
			}
			seen[key] = o
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}

	// 6. Ordering.
	sort.SliceStable(res.Phases, func(i, j int) bool {
		a, b := res.Phases[i], res.Phases[j]
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Name < b.Name
	})
	for _, ph := range res.Phases {
		sort.SliceStable(ph.Objects, func(i, j int) bool {
			a, b := ph.Objects[i], ph.Objects[j]
			if a.Weight != b.Weight {
				return a.Weight < b.Weight
			}
			if wa, wb := Wave(a), Wave(b); wa != wb {
				return wa < wb
			}
			if a.Namespace() != b.Namespace() {
				return a.Namespace() < b.Namespace()
			}
			if a.GroupKind() != b.GroupKind() {
				return a.GroupKind() < b.GroupKind()
			}
			return a.Name() < b.Name()
		})
	}
	return warnings, nil
}

func lookupDef(prof *profile.Profile, crds *crd.Set, o *Object) *types.TypeDef {
	g := objectGVK(o)
	if td := prof.Bundle.ForGVK(g); td != nil {
		return td
	}
	if crds != nil {
		return crds.ForGVK(g)
	}
	return nil
}

func objectGVK(o *Object) types.GVK {
	g := types.GVK{Group: o.Group(), Kind: o.Kind()}
	g.Version = o.APIVersion()
	if g.Group != "" {
		g.Version = g.Version[len(g.Group)+1:]
	}
	return g
}

func orUnknown(s string) string {
	if s == "" {
		return "<dict>"
	}
	return s
}
