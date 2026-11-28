// Package release stores release revisions in the cluster and serializes
// operations on a release (docs/07 "Release storage", "Locking").
package release

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// Status of a revision (docs/07 "Release storage").
type Status string

const (
	StatusPendingInstall  Status = "pending-install"
	StatusPendingUpgrade  Status = "pending-upgrade"
	StatusPendingRollback Status = "pending-rollback"
	StatusDeployed        Status = "deployed"
	StatusFailed          Status = "failed"
	StatusSuperseded      Status = "superseded"
	StatusUninstalling    Status = "uninstalling"
	StatusUninstalled     Status = "uninstalled"
)

// Pending reports whether the status is one of pending-*.
func (s Status) Pending() bool {
	return s == StatusPendingInstall || s == StatusPendingUpgrade || s == StatusPendingRollback || s == StatusUninstalling
}

// Operations, as phases' when= lists name them.
const (
	OpInstall   = "install"
	OpUpgrade   = "upgrade"
	OpRollback  = "rollback"
	OpUninstall = "uninstall"
)

// PendingStatus returns the pending status of an operation.
func PendingStatus(op string) Status {
	switch op {
	case OpInstall:
		return StatusPendingInstall
	case OpRollback:
		return StatusPendingRollback
	case OpUninstall:
		return StatusUninstalling
	}
	return StatusPendingUpgrade
}

// Revision is one stored revision of a release. Its JSON form is the
// payload of docs/07 "Release storage".
type Revision struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Revision  int    `json:"revision"`
	Status    Status `json:"status"`
	Operation string `json:"operation"`
	// RollbackOf is the revision a rollback restored.
	RollbackOf int `json:"rollbackOf,omitempty"`

	Package Package `json:"package"`
	// Values are the merged user values (values files, inline values and
	// --set flags; not defaults), sensitive fields included, with maps in
	// source order (values.MarshalOrderedJSON).
	Values json.RawMessage `json:"values"`
	// Sensitive lists the values paths marked sensitive, for redaction.
	Sensitive []string `json:"sensitive,omitempty"`
	// Transforms are inline copies of the release transforms, Starlark
	// sources embedded.
	Transforms json.RawMessage `json:"transforms"`
	Policy     json.RawMessage `json:"policy"`
	Profile    Profile         `json:"profile"`

	PiriVersion  string `json:"piriVersion"`
	RenderDigest string `json:"renderDigest"`
	// Manifest is the canonical rendered YAML (all phases).
	Manifest  string      `json:"manifest"`
	Phases    []PhaseInfo `json:"phases"`
	Inventory []Entry     `json:"inventory"`
	Notes     string      `json:"notes"`

	// PhaseResults are the per-phase outcomes of the operation.
	PhaseResults []PhaseResult `json:"phaseResults,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
	// HistoryMax is the history limit the operation applied.
	HistoryMax int `json:"historyMax,omitempty"`

	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	Error      *Error     `json:"error"`
}

// Package identifies the rendered package.
type Package struct {
	Ref     string `json:"ref"`
	Digest  string `json:"digest,omitempty"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Profile records the kube profile the release was rendered for.
type Profile struct {
	KubeVersion        string `json:"kubeVersion"`
	APIResourcesDigest string `json:"apiResourcesDigest"`
	// APIVersions are extra APIs added with --api-versions.
	APIVersions []string `json:"apiVersions,omitempty"`
}

// PhaseInfo holds a phase's options, so stored manifests can be applied
// again (rollback) without re-rendering.
type PhaseInfo struct {
	Name      string   `json:"name"`
	Order     int      `json:"order"`
	When      []string `json:"when"`
	Wait      string   `json:"wait"`
	Timeout   string   `json:"timeout,omitempty"`
	Cleanup   string   `json:"cleanup"`
	OnFailure string   `json:"onFailure"`
}

// Ephemeral reports whether the phase's objects are deleted again
// (docs/07 "Persistent vs ephemeral objects").
func (p PhaseInfo) Ephemeral() bool { return p.Cleanup != "" && p.Cleanup != "never" }

// Runs reports whether the phase runs in an operation.
func (p PhaseInfo) Runs(op string) bool {
	for _, w := range p.When {
		if w == op {
			return true
		}
	}
	return false
}

// Entry is one object of the inventory.
type Entry struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Hash      string `json:"hash"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
}

// APIVersion returns "group/version" or "version" for the core group.
func (e Entry) APIVersion() string {
	if e.Group == "" {
		return e.Version
	}
	return e.Group + "/" + e.Version
}

// Key identifies the object independent of its API version.
func (e Entry) Key() string { return Key(e.Group, e.Kind, e.Namespace, e.Name) }

// String is "group/Kind namespace/name".
func (e Entry) String() string {
	gk := e.Kind
	if e.Group != "" {
		gk = e.Group + "/" + e.Kind
	}
	if e.Namespace != "" {
		return gk + " " + e.Namespace + "/" + e.Name
	}
	return gk + " " + e.Name
}

// Key identifies an object by group, kind, namespace and name.
func Key(group, kind, namespace, name string) string {
	return group + "/" + kind + "/" + namespace + "/" + name
}

// PhaseResult is the outcome of one phase in an operation.
type PhaseResult struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // succeeded, failed, continued, skipped
	Message string `json:"message,omitempty"`
}

// Error describes why an operation failed.
type Error struct {
	Message string `json:"message"`
	Phase   string `json:"phase,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// MaxNameLength keeps label values (63) and Secret and Lease names valid.
const MaxNameLength = 53

// ValidateName checks a release name.
func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid release name %q: use lowercase letters, digits and '-', starting and ending with a letter or digit", name)
	}
	if len(name) > MaxNameLength {
		return fmt.Errorf("invalid release name %q: at most %d characters", name, MaxNameLength)
	}
	return nil
}
