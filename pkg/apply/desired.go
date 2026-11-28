// Package apply turns rendered objects into cluster state (docs/07): plan
// and diff with server-side dry-runs, server-side apply in phases and
// waves, readiness waits, generated secrets, pruning, rollback and
// uninstall, with every operation recorded as a release revision.
package apply

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"piri.dev/piri/pkg/release"
	"piri.dev/piri/pkg/render"
)

// Object annotations and labels piri reads at apply time.
const (
	AnnotationGenerate  = "piri.dev/generate"
	AnnotationPrune     = "piri.dev/prune"
	AnnotationWait      = "piri.dev/wait"
	AnnotationPhase     = render.AnnotationPhase
	AnnotationReleaseNS = render.AnnotationReleaseNS
	LabelRelease        = render.LabelRelease
)

// FieldManager is the SSA field manager of applied objects; generated
// Secret keys are owned by GenerateManager so they're never part of the
// main apply (docs/07 "Generated secrets").
const (
	FieldManager    = "piri"
	GenerateManager = "piri-generate"
)

// Obj is one object to apply.
type Obj struct {
	U     *unstructured.Unstructured
	Phase string
	// Origin is where the object was built ("redis@1.2.0 main.star:3:9").
	Origin string
	// Generated holds Secret key values a Helm chart generated, for keys
	// the live Secret doesn't have yet (only from a render).
	Generated map[string][]byte
}

// Weight orders the objects of a phase before kind waves (the
// piri.dev/weight annotation, from Helm hook weights; docs/08).
func (o *Obj) Weight() int {
	w, _ := strconv.Atoi(o.U.GetAnnotations()[render.AnnotationWeight])
	return w
}

// Ref is "group/Kind namespace/name".
func (o *Obj) Ref() string { return ref(o.U) }

// Key identifies the object independent of its API version.
func (o *Obj) Key() string {
	gv := o.U.GroupVersionKind()
	return release.Key(gv.Group, gv.Kind, o.U.GetNamespace(), o.U.GetName())
}

// Wave is the object's apply wave (docs/07 "Ordering within a phase").
func (o *Obj) Wave() int { return render.WaveOf(o.U.GetAPIVersion(), o.U.GetKind()) }

func ref(u *unstructured.Unstructured) string {
	gk := u.GroupVersionKind().GroupKind().String()
	if g := u.GroupVersionKind().Group; g != "" {
		gk = g + "/" + u.GetKind()
	} else {
		gk = u.GetKind()
	}
	if ns := u.GetNamespace(); ns != "" {
		return gk + " " + ns + "/" + u.GetName()
	}
	return gk + " " + u.GetName()
}

// Desired is the state an operation applies: phases and their objects,
// plus everything the revision records about how they were produced.
type Desired struct {
	Phases  []release.PhaseInfo
	Objects []*Obj

	Package      release.Package
	Values       json.RawMessage
	Sensitive    []string
	Transforms   json.RawMessage
	Policy       json.RawMessage
	Profile      release.Profile
	Manifest     string
	RenderDigest string
	Notes        string

	// secrets are sensitive strings to mask in output.
	secrets []string
}

// Phase returns a phase's options.
func (d *Desired) Phase(name string) (release.PhaseInfo, bool) {
	for _, p := range d.Phases {
		if p.Name == name {
			return p, true
		}
	}
	return release.PhaseInfo{}, false
}

// FromRender builds the desired state from a fresh render.
func FromRender(res *render.Result) (*Desired, error) {
	manifest, err := res.YAML(render.OutputOptions{})
	if err != nil {
		return nil, err
	}
	d := &Desired{Manifest: manifest, Notes: res.Notes, RenderDigest: digest([]byte(manifest))}
	for _, p := range res.Phases {
		d.Phases = append(d.Phases, release.PhaseInfo{Name: p.Name, Order: p.Order, When: p.When, Wait: p.Wait, Timeout: p.Timeout, Cleanup: p.Cleanup, OnFailure: p.OnFailure})
		for _, o := range p.Objects {
			u, err := toUnstructured(o.Data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", o.Ref(), err)
			}
			d.Objects = append(d.Objects, &Obj{U: u, Phase: p.Name, Origin: o.Origin(), Generated: o.Generated})
		}
	}
	if res.UserValues != nil {
		if d.Values, err = res.UserValues.MarshalOrderedJSON(); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for _, s := range res.Sensitive() {
		if !seen[s.Path] {
			seen[s.Path] = true
			d.Sensitive = append(d.Sensitive, s.Path)
		}
		d.secrets = append(d.secrets, s.Value)
	}
	sort.Strings(d.Sensitive)
	d.Package = release.Package{Ref: res.PackageRef, Digest: res.PackageDigest, Name: res.Package.Metadata.Name, Version: res.Package.Metadata.Version}
	return d, nil
}

// FromRevision rebuilds the desired state of a stored revision from its
// manifest, without rendering (docs/07 "Rollback").
func FromRevision(r *release.Revision) (*Desired, error) {
	d := &Desired{
		Phases: r.Phases, Package: r.Package, Values: r.Values, Sensitive: r.Sensitive, Transforms: r.Transforms,
		Policy: r.Policy, Profile: r.Profile, Manifest: r.Manifest, RenderDigest: r.RenderDigest, Notes: r.Notes,
	}
	objs, err := ParseManifest(r.Manifest)
	if err != nil {
		return nil, fmt.Errorf("revision %d: stored manifest: %w", r.Revision, err)
	}
	for _, u := range objs {
		ph := u.GetAnnotations()[AnnotationPhase]
		if _, ok := d.Phase(ph); !ok {
			return nil, fmt.Errorf("revision %d: %s is in phase %q, which the revision doesn't list", r.Revision, ref(u), ph)
		}
		d.Objects = append(d.Objects, &Obj{U: u, Phase: ph})
	}
	return d, nil
}

// ParseManifest decodes a multi-document YAML stream into objects.
func ParseManifest(s string) ([]*unstructured.Unstructured, error) {
	dec := yaml.NewDecoder(strings.NewReader(s))
	var out []*unstructured.Unstructured
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if m == nil {
			continue
		}
		u, err := toUnstructured(m)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

// toUnstructured converts a plain object through JSON, so numbers have the
// types apimachinery expects (int64, float64).
func toUnstructured(m map[string]any) (*unstructured.Unstructured, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(b); err != nil {
		return nil, err
	}
	return u, nil
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// hashObject is the inventory hash: sha256 of the object's canonical JSON.
func hashObject(u *unstructured.Unstructured) string {
	b, _ := json.Marshal(u.Object) // map keys are sorted
	return digest(b)
}

// entry returns the inventory entry of an object.
func entry(o *Obj, ephemeral bool) release.Entry {
	gvk := o.U.GroupVersionKind()
	return release.Entry{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.U.GetNamespace(), Name: o.U.GetName(), Phase: o.Phase, Hash: hashObject(o.U), Ephemeral: ephemeral}
}

// mask replaces sensitive strings in text.
func (d *Desired) mask(s string) string {
	for _, v := range d.secrets {
		if len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "<sensitive>")
		}
	}
	return s
}

// canonicalYAML renders an object as YAML with sorted keys.
func canonicalYAML(obj map[string]any) string {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	_ = enc.Encode(obj)
	return buf.String()
}
