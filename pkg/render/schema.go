package render

import (
	"fmt"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/schema"
)

// Schema evaluates the values schema of the package in req.Package.
// Only Package, the profile fields (Profile, ProfileFile, KubeVersion,
// APIVersions), MaxSteps and Debug are used: s.k8s and s.crd types come
// from the kube profile's Kubernetes version.
func Schema(req Request) (*schema.Schema, error) {
	rs := req.Resolver
	if rs == nil {
		rs = &resolve.Resolver{}
	}
	tree, err := rs.Resolve(req.Context, req.Package)
	if err != nil {
		return nil, stageErr("package", err)
	}
	defer tree.Close()
	m := tree.Manifest()
	if m.Spec.Type == manifest.TypeLibrary {
		return nil, stageErr("package", fmt.Errorf("%s is a library package; libraries have no values schema", m.Metadata.Name))
	}
	prof, err := resolveProfile(m, req)
	if err != nil {
		return nil, stageErr("profile", err)
	}
	ev, err := eval.New(eval.Options{Root: tree, Profile: prof, MaxSteps: req.MaxSteps, Debug: req.Debug})
	if err != nil {
		return nil, stageErr("package", err)
	}
	sch, _, err := ev.Schema(ev.Root())
	if err != nil {
		return nil, stageErr("schema", err)
	}
	return sch, nil
}

// ExportSchema returns the package's values schema as JSON Schema 2020-12,
// canonically encoded (docs/05 "JSON Schema export"). This is the content
// of the schema layer of a pushed package (docs/03 "OCI artifact format").
func ExportSchema(req Request) ([]byte, error) {
	sch, err := Schema(req)
	if err != nil {
		return nil, err
	}
	out, err := schema.ExportJSON(sch)
	if err != nil {
		return nil, stageErr("schema", err)
	}
	return out, nil
}

// ResolveProfile returns the kube profile a request renders against for a
// package (the request's profile fields, else the package's
// defaultProfile, else the newest bundled minor).
func ResolveProfile(m *manifest.Manifest, req Request) (*profile.Profile, error) {
	return resolveProfile(m, req)
}
