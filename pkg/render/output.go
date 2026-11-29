package render

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/render/canon"
)

// OutputOptions controls serialization.
type OutputOptions struct {
	// SourceComments adds "# Source:" comments (YAML only).
	SourceComments bool
	// Phase limits output to one phase.
	Phase string
}

func (r *Result) phases(opts OutputOptions) ([]*Phase, error) {
	if opts.Phase == "" {
		return r.Phases, nil
	}
	for _, p := range r.Phases {
		if p.Name == opts.Phase {
			return []*Phase{p}, nil
		}
	}
	var names []string
	for _, p := range r.Phases {
		names = append(names, p.Name)
	}
	return nil, fmt.Errorf("no phase %q (phases: %s)", opts.Phase, strings.Join(names, ", "))
}

func (r *Result) origin() string {
	return r.Package.Metadata.Name + "@" + r.Package.Metadata.Version
}

// YAML renders a multi-document stream with phase and source comments.
func (r *Result) YAML(opts OutputOptions) (string, error) {
	phases, err := r.phases(opts)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, p := range phases {
		for i, o := range p.Objects {
			doc, err := canon.YAML(o.Data)
			if err != nil {
				return "", fmt.Errorf("%s: %w", o.Ref(), err)
			}
			sb.WriteString("---\n")
			if i == 0 {
				fmt.Fprintf(&sb, "# Phase: %s\n", p.Name)
			}
			if opts.SourceComments {
				src := r.origin()
				if o.Package != "" {
					src = o.Package
				}
				if o.Source != "" {
					src += " " + o.Source
				}
				fmt.Fprintf(&sb, "# Source: %s\n", src)
			}
			sb.WriteString(doc)
			if err := r.checkSize(sb.Len()); err != nil {
				return "", err
			}
		}
	}
	return sb.String(), nil
}

// JSON renders {"phases": [...], "notes": "..."}.
func (r *Result) JSON(opts OutputOptions) (string, error) {
	phases, err := r.phases(opts)
	if err != nil {
		return "", err
	}
	type jsonPhase struct {
		Name      string           `json:"name"`
		Order     int              `json:"order"`
		When      []string         `json:"when"`
		Wait      string           `json:"wait"`
		Timeout   string           `json:"timeout,omitempty"`
		Cleanup   string           `json:"cleanup"`
		OnFailure string           `json:"onFailure"`
		Objects   []map[string]any `json:"objects"`
	}
	out := struct {
		Package     string             `json:"package"`
		Release     string             `json:"release"`
		Namespace   string             `json:"namespace"`
		KubeVersion string             `json:"kubeVersion"`
		Phases      []jsonPhase        `json:"phases"`
		Notes       string             `json:"notes,omitempty"`
		Warnings    []*diag.Diagnostic `json:"warnings,omitempty"`
	}{Package: r.origin(), Release: r.Release.Name, Namespace: r.Release.Namespace, KubeVersion: r.KubeVersion, Notes: r.Notes, Warnings: r.Warnings}
	for _, p := range phases {
		jp := jsonPhase{Name: p.Name, Order: p.Order, When: p.When, Wait: p.Wait, Timeout: p.Timeout, Cleanup: p.Cleanup, OnFailure: p.OnFailure}
		for _, o := range p.Objects {
			jp.Objects = append(jp.Objects, o.Data)
		}
		out.Phases = append(out.Phases, jp)
	}
	s, err := canon.JSON(out)
	if err == nil {
		err = r.checkSize(len(s))
	}
	if err != nil {
		return "", err
	}
	return s, nil
}

// Inventory renders one line per object: phase, group/kind, namespace/name.
func (r *Result) Inventory(opts OutputOptions) (string, error) {
	phases, err := r.phases(opts)
	if err != nil {
		return "", err
	}
	width := 12
	for _, p := range phases {
		width = max(width, len(p.Name))
	}
	var sb strings.Builder
	for _, p := range phases {
		for _, o := range p.Objects {
			ns := o.Namespace()
			if ns != "" {
				ns += "/"
			}
			fmt.Fprintf(&sb, "%-*s %-40s %s%s\n", width, p.Name, o.GroupKind(), ns, o.Name())
		}
	}
	return sb.String(), nil
}

// WriteDir writes one file per object: <dir>/<phase>/<NN>-<kind>-<name>.yaml.
// The directory must not exist or be empty.
func (r *Result) WriteDir(dir string, opts OutputOptions) error {
	phases, err := r.phases(opts)
	if err != nil {
		return err
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
		return fmt.Errorf("output directory %s is not empty", dir)
	}
	total := 0
	for _, p := range phases {
		for _, o := range p.Objects {
			doc, err := canon.YAML(o.Data)
			if err != nil {
				return fmt.Errorf("%s: %w", o.Ref(), err)
			}
			total += len(doc)
		}
	}
	if err := r.checkSize(total); err != nil {
		return err
	}
	for _, p := range phases {
		pd := filepath.Join(dir, p.Name)
		if err := os.MkdirAll(pd, 0o755); err != nil {
			return err
		}
		for i, o := range p.Objects {
			doc, err := canon.YAML(o.Data)
			if err != nil {
				return fmt.Errorf("%s: %w", o.Ref(), err)
			}
			name := fmt.Sprintf("%02d-%s-%s", i, strings.ToLower(o.Kind()), o.Name())
			if ns := o.Namespace(); ns != "" && ns != r.Release.Namespace {
				name = fmt.Sprintf("%02d-%s-%s-%s", i, strings.ToLower(o.Kind()), ns, o.Name())
			}
			if err := os.WriteFile(filepath.Join(pd, name+".yaml"), []byte(doc), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}
