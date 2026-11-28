// Package transform implements a Release file's post-render transforms
// (docs/06 "Release transforms"): strategic merge and JSON patches, common
// metadata, Starlark functions and drops, applied in order to the
// assembled render result before Normalize.
//
// Transforms are plain data (JSON/YAML), with the sources of Starlark
// transforms embedded, so release revisions can store them and re-apply
// them without the files (docs/07 "Release storage").
package transform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/labels"

	"piri.dev/piri/pkg/eval"
)

// Transform is one entry of spec.transforms. Exactly one of Patch,
// Labels/Annotations, Starlark and Drop is set.
type Transform struct {
	Patch *Patch `json:"patch,omitempty" yaml:"patch,omitempty"`

	// Labels and Annotations add top-level metadata to the objects Target
	// selects (an empty or missing target selects every object).
	Labels      map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	Target      *Target           `json:"target,omitempty" yaml:"target,omitempty"`

	Starlark *Starlark `json:"starlark,omitempty" yaml:"starlark,omitempty"`
	Drop     *Drop     `json:"drop,omitempty" yaml:"drop,omitempty"`

	// Optional allows the target to match no objects.
	Optional bool `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// Patch patches the objects Target selects with a strategic merge patch
// (Merge) or an RFC 6902 JSON patch (JSON).
type Patch struct {
	Target Target         `json:"target" yaml:"target"`
	Merge  map[string]any `json:"merge,omitempty" yaml:"merge,omitempty"`
	JSON   []any          `json:"json,omitempty" yaml:"json,omitempty"`
}

// Drop removes the objects Target selects.
type Drop struct {
	Target Target `json:"target" yaml:"target"`
}

// Starlark calls Function(objs, ctx, args) from File.
type Starlark struct {
	// File is the path as written in the Release file, relative to it.
	File     string         `json:"file" yaml:"file"`
	Function string         `json:"function,omitempty" yaml:"function,omitempty"`
	Args     map[string]any `json:"args,omitempty" yaml:"args,omitempty"`
	// Sources are the embedded files (Load fills them).
	Sources eval.Sources `json:"sources,omitempty" yaml:"sources,omitempty"`
}

// FunctionName returns Function or its default, "transform".
func (s *Starlark) FunctionName() string {
	if s.Function == "" {
		return "transform"
	}
	return s.Function
}

// Target selects objects (docs/06 "Target selectors"). Fields combine with
// AND; empty fields match everything.
type Target struct {
	Group   string `json:"group,omitempty" yaml:"group,omitempty"`
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
	// Kind, Name and Namespace accept * globs (path.Match syntax).
	Kind          string `json:"kind,omitempty" yaml:"kind,omitempty"`
	Name          string `json:"name,omitempty" yaml:"name,omitempty"`
	Namespace     string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	LabelSelector string `json:"labelSelector,omitempty" yaml:"labelSelector,omitempty"`
	Phase         string `json:"phase,omitempty" yaml:"phase,omitempty"`
	// Source is a dependency alias path ("redis" selects redis and its
	// dependencies, "redis/common" only that dependency of redis), or
	// "self" for the root package's own objects.
	Source string `json:"source,omitempty" yaml:"source,omitempty"`
}

// IsEmpty reports whether the target selects every object.
func (t *Target) IsEmpty() bool { return t == nil || *t == Target{} }

// Load decodes a spec.transforms list and embeds the sources of Starlark
// transforms, reading their files relative to baseDir. raw is YAML or
// JSON bytes, or an already decoded value ([]any from a YAML or JSON
// decoder, or []Transform). Starlark transforms that already carry
// sources (from a stored revision) aren't read again. The result is
// validated.
func Load(raw any, baseDir string) ([]Transform, error) {
	ts, err := decode(raw)
	if err != nil {
		return nil, err
	}
	for i := range ts {
		if s := ts[i].Starlark; s != nil && len(s.Sources) == 0 && s.File != "" {
			src, err := eval.ReadSources(baseDir, s.File)
			if err != nil {
				return nil, fmt.Errorf("transforms[%d]: starlark: %v", i, err)
			}
			s.Sources = src
		}
	}
	if err := Validate(ts); err != nil {
		return nil, err
	}
	return ts, nil
}

func decode(raw any) ([]Transform, error) {
	var data []byte
	switch x := raw.(type) {
	case nil:
		return nil, nil
	case []Transform:
		// Deep copy through JSON, so callers' values aren't shared.
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		data = b
	case []byte:
		var v any
		if err := yaml.Unmarshal(x, &v); err != nil {
			return nil, fmt.Errorf("transforms: %v", err)
		}
		return decode(v)
	case string:
		return decode([]byte(x))
	default:
		b, err := json.Marshal(jsonable(raw))
		if err != nil {
			return nil, fmt.Errorf("transforms: %v", err)
		}
		data = b
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var ts []Transform
	if err := dec.Decode(&ts); err != nil {
		return nil, fmt.Errorf("transforms: %v", err)
	}
	for i := range ts {
		ts[i].normalizeNumbers()
	}
	return ts, nil
}

// jsonable converts map[any]any (from some YAML decoders) to map[string]any.
func jsonable(v any) any {
	switch x := v.(type) {
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, v := range x {
			m[fmt.Sprint(k)] = jsonable(v)
		}
		return m
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, v := range x {
			m[k] = jsonable(v)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = jsonable(v)
		}
		return out
	}
	return v
}

func (t *Transform) normalizeNumbers() {
	if t.Patch != nil {
		if t.Patch.Merge != nil {
			t.Patch.Merge = fromJSONNumbers(t.Patch.Merge).(map[string]any)
		}
		if t.Patch.JSON != nil {
			t.Patch.JSON = fromJSONNumbers(t.Patch.JSON).([]any)
		}
	}
	if t.Starlark != nil && t.Starlark.Args != nil {
		t.Starlark.Args = fromJSONNumbers(t.Starlark.Args).(map[string]any)
	}
}

// Validate checks a transform list.
func Validate(ts []Transform) error {
	var errs []error
	for i := range ts {
		if err := ts[i].validate(); err != nil {
			errs = append(errs, fmt.Errorf("transforms[%d] (%s): %v", i, ts[i].Describe(), err))
		}
	}
	return errors.Join(errs...)
}

func (t *Transform) validate() error {
	n := 0
	if t.Patch != nil {
		n++
	}
	if t.Labels != nil || t.Annotations != nil {
		n++
	}
	if t.Starlark != nil {
		n++
	}
	if t.Drop != nil {
		n++
	}
	if n != 1 {
		return errors.New("set exactly one of patch, labels/annotations, starlark and drop")
	}
	if t.Target != nil && t.Labels == nil && t.Annotations == nil {
		return errors.New("target belongs inside patch or drop; only labels/annotations take a top-level target")
	}
	switch {
	case t.Patch != nil:
		p := t.Patch
		if (p.Merge == nil) == (p.JSON == nil) {
			return errors.New("patch: set exactly one of merge and json")
		}
		if p.JSON != nil {
			if _, err := jsonPatch(p.JSON); err != nil {
				return fmt.Errorf("patch.json: %v", err)
			}
		}
		return p.Target.validate("patch.target")
	case t.Drop != nil:
		return t.Drop.Target.validate("drop.target")
	case t.Starlark != nil:
		s := t.Starlark
		if s.File == "" {
			return errors.New("starlark.file is required")
		}
		if !strings.HasSuffix(s.File, ".star") {
			return errors.New("starlark.file must end in .star")
		}
		if t.Optional {
			return errors.New("optional applies to transforms with a target, not to starlark")
		}
		if len(s.Sources) == 0 {
			return errors.New("starlark: sources are not embedded (use transform.Load)")
		}
		if _, ok := s.Sources[path.Base(s.File)]; !ok {
			return fmt.Errorf("starlark: the source of %s is not embedded", s.File)
		}
		return nil
	default:
		for k := range t.Labels {
			if k == "" {
				return errors.New("labels: empty key")
			}
		}
		if t.Target != nil {
			return t.Target.validate("target")
		}
		return nil
	}
}

func (t *Target) validate(where string) error {
	for _, g := range []struct{ name, v string }{{"kind", t.Kind}, {"name", t.Name}, {"namespace", t.Namespace}} {
		if _, err := path.Match(g.v, ""); err != nil {
			return fmt.Errorf("%s.%s: invalid glob %q", where, g.name, g.v)
		}
	}
	if t.LabelSelector != "" {
		if _, err := labels.Parse(t.LabelSelector); err != nil {
			return fmt.Errorf("%s.labelSelector: %v", where, err)
		}
	}
	if err := checkSource(t.Source); err != nil {
		return fmt.Errorf("%s.source: %v", where, err)
	}
	return nil
}

// checkSource checks a target's source: "self" or an alias path.
func checkSource(s string) error {
	if s == "" || s == "self" {
		return nil
	}
	for _, a := range strings.Split(s, "/") {
		if a == "" || a == "self" {
			return fmt.Errorf("%q: want self or a dependency alias path such as redis or redis/common", s)
		}
	}
	return nil
}

// Describe returns a short description for messages ("patch
// Deployment/myapp", "starlark transforms/sidecar.star").
func (t *Transform) Describe() string {
	switch {
	case t.Patch != nil:
		return "patch " + t.Patch.Target.String()
	case t.Drop != nil:
		return "drop " + t.Drop.Target.String()
	case t.Starlark != nil:
		return "starlark " + t.Starlark.File
	case t.Labels != nil || t.Annotations != nil:
		return "metadata " + t.Target.String()
	}
	return "empty"
}

func (t *Target) String() string {
	if t.IsEmpty() {
		return "{all objects}"
	}
	var parts []string
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	add("group", t.Group)
	add("version", t.Version)
	add("kind", t.Kind)
	add("name", t.Name)
	add("namespace", t.Namespace)
	add("labelSelector", t.LabelSelector)
	add("phase", t.Phase)
	add("source", t.Source)
	return "{" + strings.Join(parts, " ") + "}"
}
