package resolve

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"

	"piri.dev/piri/pkg/manifest"
)

// checkVersion checks a path dependency's version against the declared
// constraint. Constraints use npm/Cargo syntax (docs/03 "Version
// constraints"); Masterminds/semver implements ^, ~, ranges and x.
// Pre-releases match only when the constraint names one.
func checkVersion(m *manifest.Manifest, constraint string) error {
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return fmt.Errorf("version %q: %v", constraint, err)
	}
	v, err := semver.StrictNewVersion(m.Metadata.Version)
	if err != nil {
		return err
	}
	if v.Prerelease() != "" && !strings.Contains(constraint, "-") {
		return fmt.Errorf("%s is a pre-release, which version %q doesn't select", m.Metadata.Version, constraint)
	}
	if !c.Check(v) {
		return fmt.Errorf("%s@%s doesn't satisfy version %q", m.Metadata.Name, m.Metadata.Version, constraint)
	}
	return nil
}
