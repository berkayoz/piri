package render

import (
	"fmt"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/values"
)

// packageCRD is one CustomResourceDefinition shipped by the package
// (spec.crds.install or spec.crds.typesOnly in piri.yaml).
type packageCRD struct {
	File    string
	Index   int // document index within File
	Object  map[string]any
	Install bool
}

// loadCRDs reads the CRDs the manifest lists. A pattern that matches no
// file is an error, so a typo doesn't silently drop CRDs.
func loadCRDs(pkg *pkgsrc.Package) ([]*packageCRD, error) {
	spec := pkg.Manifest.Spec.CRDs
	var out []*packageCRD
	seen := map[string]bool{}
	for _, group := range []struct {
		field    string
		patterns []string
		install  bool
	}{{"spec.crds.install", spec.Install, true}, {"spec.crds.typesOnly", spec.TypesOnly, false}} {
		for _, pat := range group.patterns {
			files, err := pkg.Glob(pat)
			if err != nil {
				return nil, fmt.Errorf("%s: %v", group.field, err)
			}
			if len(files) == 0 {
				return nil, fmt.Errorf("%s: pattern %q matches no files", group.field, pat)
			}
			for _, f := range files {
				if seen[f] {
					continue
				}
				seen[f] = true
				crds, err := readCRDFile(pkg, f, group.install)
				if err != nil {
					return nil, fmt.Errorf("%s: %v", group.field, err)
				}
				out = append(out, crds...)
			}
		}
	}
	return out, nil
}

func readCRDFile(pkg *pkgsrc.Package, file string, install bool) ([]*packageCRD, error) {
	data, err := pkg.ReadFile(file)
	if err != nil {
		return nil, err
	}
	docs, err := canon.DecodeYAML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	var out []*packageCRD
	for i, d := range docs {
		if d == nil {
			continue
		}
		m, ok := d.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: document %d is not an object", file, i+1)
		}
		if m["apiVersion"] != "apiextensions.k8s.io/v1" || m["kind"] != "CustomResourceDefinition" {
			return nil, fmt.Errorf("%s: document %d is %v %v, want apiextensions.k8s.io/v1 CustomResourceDefinition", file, i+1, m["apiVersion"], m["kind"])
		}
		c := &packageCRD{File: file, Index: i, Object: m, Install: install}
		if _, _, _, _, err := c.info(); err != nil {
			return nil, fmt.Errorf("%s: document %d: %v", file, i+1, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// info extracts the group, kind, served versions and scope.
func (c *packageCRD) info() (group, kind string, versions []string, namespaced bool, err error) {
	spec, _ := c.Object["spec"].(map[string]any)
	names, _ := spec["names"].(map[string]any)
	group, _ = spec["group"].(string)
	kind, _ = names["kind"].(string)
	scope, _ := spec["scope"].(string)
	if group == "" || kind == "" {
		return "", "", nil, false, fmt.Errorf("spec.group and spec.names.kind are required")
	}
	switch scope {
	case "Namespaced":
		namespaced = true
	case "Cluster":
	default:
		return "", "", nil, false, fmt.Errorf("spec.scope must be Namespaced or Cluster, got %q", scope)
	}
	vs, _ := spec["versions"].([]any)
	for _, v := range vs {
		vm, _ := v.(map[string]any)
		if name, _ := vm["name"].(string); name != "" {
			if served, ok := vm["served"].(bool); !ok || served {
				versions = append(versions, name)
			}
		}
	}
	if len(versions) == 0 {
		return "", "", nil, false, fmt.Errorf("spec.versions lists no served version")
	}
	return group, kind, versions, namespaced, nil
}

// applyCRDs registers CRD scopes with the profile (so namespaces are
// defaulted and the kinds are not "unknown") and adds the CRDs listed in
// spec.crds.install to the crds phase.
func applyCRDs(res *Result, prof *profile.Profile, crds []*packageCRD) {
	var phase *Phase
	for _, c := range crds {
		group, kind, versions, namespaced, _ := c.info()
		for _, v := range versions {
			prof.AddScope(group+"/"+v, kind, namespaced)
		}
		if !c.Install {
			continue
		}
		if phase == nil {
			for _, p := range res.Phases {
				if p.Name == eval.PhaseCRDs {
					phase = p
				}
			}
			if phase == nil {
				d := eval.DefaultPhase(eval.PhaseCRDs, eval.OrderCRDs)
				phase = &Phase{Name: d.Name, Order: d.Order, When: d.When, Wait: d.Wait, Timeout: d.Timeout, Cleanup: d.Cleanup, OnFailure: d.OnFailure}
				res.Phases = append(res.Phases, phase)
			}
		}
		src := c.File
		if c.Index > 0 {
			src = fmt.Sprintf("%s#%d", c.File, c.Index+1)
		}
		phase.Objects = append(phase.Objects, &Object{Data: values.DeepCopy(c.Object).(map[string]any), Phase: phase.Name, Source: src})
	}
}
