package cli

import (
	"encoding/json"
	"fmt"

	"piri.dev/piri/pkg/apply"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/kube"
	"piri.dev/piri/pkg/policy"
	"piri.dev/piri/pkg/release"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/transform"
)

// profileWithAPIs adds --api-versions entries to a discovered profile.
func profileWithAPIs(d *kube.Discovered, extra []string) (*profile.Profile, error) {
	return profile.FromFile(d.File, extra)
}

// releaseRender sets the Release file's transforms and policy on a render
// (docs/06 "Release transforms", "Configuration and custom rules"). Starlark
// files resolve against the Release file and are embedded. A --policy file
// replaces spec.policy (flags override the file).
func (f *releaseFlags) releaseRender(req *render.Request, in *releaseInput) error {
	rf := in.file
	if rf == nil {
		return nil
	}
	if len(rf.Spec.Transforms) > 0 {
		ts, err := transform.Load(rf.Spec.Transforms, rf.Dir)
		if err != nil {
			return fmt.Errorf("%s: spec.transforms: %w", rf.Path, err)
		}
		req.Transforms = ts
	}
	if req.Policy == nil && len(rf.Spec.Policy) > 0 {
		cfg, err := policy.FromSpec(rf.Spec.Policy, rf.Dir)
		if err != nil {
			return fmt.Errorf("%s: spec.policy: %w", rf.Path, err)
		}
		req.Policy = cfg
	}
	return nil
}

// recordInputs stores the transforms and policy of a render in the
// revision, Starlark sources embedded (docs/07 "Release storage").
func (f *releaseFlags) recordInputs(d *apply.Desired, req *render.Request) error {
	ts := req.Transforms
	if ts == nil {
		ts = []transform.Transform{}
	}
	var err error
	if d.Transforms, err = json.Marshal(ts); err != nil {
		return err
	}
	cfg := req.Policy
	if cfg == nil {
		cfg = &policy.Config{}
	}
	d.Policy, err = json.Marshal(cfg)
	return err
}

// storedInputs sets a revision's stored transforms and policy on a render
// (rollback --rerender). The sources are embedded, so no files are read.
func storedInputs(req *render.Request, r *release.Revision) error {
	if len(r.Transforms) > 0 && string(r.Transforms) != "null" {
		ts, err := transform.Load([]byte(r.Transforms), "")
		if err != nil {
			return fmt.Errorf("revision %d: stored transforms: %w", r.Revision, err)
		}
		req.Transforms = ts
	}
	if len(r.Policy) > 0 && string(r.Policy) != "null" {
		var cfg policy.Config
		if err := json.Unmarshal(r.Policy, &cfg); err != nil {
			return fmt.Errorf("revision %d: stored policy: %w", r.Revision, err)
		}
		req.Policy = &cfg
	}
	return nil
}
