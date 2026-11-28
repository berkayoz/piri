package cli

import (
	"context"
	"fmt"

	"github.com/Masterminds/semver/v3"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/schema/jsonschema"
)

// bump classifies a version change: 2 major, 1 minor, 0 patch, -1 none or
// a downgrade. Below 1.0.0 a minor bump counts as major (the SemVer and
// Cargo convention that 0.x minor releases may break).
func bump(old, cur *semver.Version) int {
	switch {
	case !cur.GreaterThan(old):
		return -1
	case cur.Major() > old.Major():
		return 2
	case cur.Major() == 0 && cur.Minor() > old.Minor():
		return 2
	case cur.Minor() > old.Minor():
		return 1
	case cur.Major() == 0 && cur.Patch() > old.Patch():
		return 1 // 0.x patch releases may add values
	}
	return 0
}

// checkAgainst compares the package's exported values schema with a
// previous release's (docs/03 "Versioning guidance"): breaking changes
// need a major bump, additions a minor bump, and changed defaults are
// reported unless the bump is major.
func checkAgainst(ctx context.Context, g *globals, dir, ref string, r *lintReport) {
	errf := func(format string, args ...any) {
		d := diag.New("lint", fmt.Sprintf(format, args...))
		r.add(d, "")
	}
	prev, err := g.showPackage(ctx, ref, "")
	if err != nil {
		errf("--against: %v", err)
		return
	}
	defer prev.close()
	cur, err := g.showPackage(ctx, dir, "")
	if err != nil {
		errf("%v", err)
		return
	}
	defer cur.close()
	if prev.Manifest.Metadata.Name != cur.Manifest.Metadata.Name {
		r.warnf("--against %s is package %s, not %s", ref, prev.Manifest.Metadata.Name, cur.Manifest.Metadata.Name)
	}
	ov := semver.MustParse(prev.Manifest.Metadata.Version)
	nv := semver.MustParse(cur.Manifest.Metadata.Version)
	b := bump(ov, nv)
	if b < 0 {
		r.warnf("version %s is not newer than %s (%s)", nv, ov, ref)
	}
	oldSchema, oldKube, err := prev.schema()
	if err != nil {
		errf("--against %s: schema: %v", ref, err)
		return
	}
	newSchema, newKube, err := cur.schema()
	if err != nil {
		errf("schema: %v", err)
		return
	}
	if oldSchema == nil || newSchema == nil {
		return // libraries have no values
	}
	changes, err := jsonschema.Diff(oldSchema, newSchema)
	if err != nil {
		errf("--against: %v", err)
		return
	}
	note := fmt.Sprintf("compared with %s %s", prev.Manifest.Metadata.Name, ov)
	if oldKube != "" && newKube != "" && oldKube != newKube {
		note += fmt.Sprintf(" (schemas exported for Kubernetes %s and %s; s.k8s types may differ)", oldKube, newKube)
	}
	for _, c := range changes {
		var d *diag.Diagnostic
		switch {
		case c.Level == jsonschema.Breaking && b < 2:
			d = diag.New("lint", fmt.Sprintf("breaking values change needs a major version bump (%s -> %s): %s", ov, nv, c))
		case c.Level == jsonschema.Behavior && b < 2:
			d = diag.New("lint", fmt.Sprintf("changed default; if it changes rendered behavior significantly, bump the major version: %s", c))
			d.Severity = diag.Warning
		case c.Level == jsonschema.Compatible && b == 0:
			d = diag.New("lint", fmt.Sprintf("values change needs a minor version bump (%s -> %s): %s", ov, nv, c))
			d.Severity = diag.Warning
		}
		if d != nil {
			r.add(d, note)
		}
	}
}
