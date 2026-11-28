package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/schema/jsonschema"
)

// shownPackage is a package's metadata: for OCI references it comes from
// the config and the schema and README layers, without fetching or running
// the package's code (docs/03 "OCI artifact format").
type shownPackage struct {
	Manifest *manifest.Manifest
	Ref      string
	// schema returns the exported JSON Schema (nil for libraries) and the
	// Kubernetes version it was exported for ("" if unknown).
	schema func() ([]byte, string, error)
	readme func() ([]byte, error)
	close  func()
}

// showPackage opens a package reference for inspection.
func (g *globals) showPackage(ctx context.Context, ref, version string) (*shownPackage, error) {
	if registry.IsRef(ref) {
		s, err := g.store()
		if err != nil {
			return nil, err
		}
		p, err := pinPackage(ctx, s, ref, version)
		if err != nil {
			return nil, err
		}
		sp := &shownPackage{Manifest: p.Manifest, Ref: p.Ref.String(), close: func() {}}
		sp.schema = func() ([]byte, string, error) {
			b, err := s.Layer(ctx, p, registry.SchemaMediaType)
			kv := ""
			if l := p.Layer(registry.SchemaMediaType); l != nil {
				kv = l.Annotations[registry.AnnotationSchemaKubeVersion]
			}
			return b, kv, err
		}
		sp.readme = func() ([]byte, error) { return s.Layer(ctx, p, registry.ReadmeMediaType) }
		return sp, nil
	}
	if version != "" {
		return nil, fmt.Errorf("--version applies to oci:// references only")
	}
	// Local packages: the schema comes from evaluating schema.star, which
	// is the author's own code.
	dir, cleanup := ref, func() {}
	if archive.IsArchive(ref) {
		data, err := os.ReadFile(ref)
		if err != nil {
			return nil, err
		}
		tmp, err := os.MkdirTemp("", "piri-show-")
		if err != nil {
			return nil, err
		}
		dir, cleanup = filepath.Join(tmp, "pkg"), func() { os.RemoveAll(tmp) }
		if err := extractTo(data, dir); err != nil {
			cleanup()
			return nil, err
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, manifest.FileName))
	if err != nil {
		cleanup()
		return nil, err
	}
	m, err := manifest.Parse(data)
	if err != nil {
		cleanup()
		return nil, err
	}
	sp := &shownPackage{Manifest: m, Ref: ref, close: cleanup}
	sp.schema = func() ([]byte, string, error) {
		if m.Spec.Type != manifest.TypeApplication {
			return nil, "", nil
		}
		req := render.Request{Context: ctx, Package: dir, Resolver: g.resolver()}
		prof, err := render.ResolveProfile(m, req)
		if err != nil {
			return nil, "", err
		}
		b, err := render.ExportSchema(req)
		return b, prof.Version.String(), err
	}
	sp.readme = func() ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, "README.md"))
		if os.IsNotExist(err) {
			return nil, nil
		}
		return b, err
	}
	return sp, nil
}

func newShowCmd(g *globals) *cobra.Command {
	var version, output, schemaURL string
	cmd := &cobra.Command{
		Use:   "show manifest|values|schema|readme <package>",
		Short: "Inspect a package without running its code",
		Long: `Inspect a package. For oci:// references only the package's metadata is
fetched (config, schema and README layers); its code isn't downloaded or run.

  manifest  piri.yaml (-o json for JSON)
  values    a commented values.yaml generated from the schema, with a
            yaml-language-server modeline pointing at --schema-url
  schema    the values JSON Schema
  readme    README.md`,
		Example: `  piri show values oci://ghcr.io/acme/myapp:1.4.0 > values.yaml
  piri show schema oci://ghcr.io/acme/myapp:1.4.0 > values.schema.json`,
		Args:      cobra.ExactArgs(2),
		ValidArgs: []string{"manifest", "values", "schema", "readme"},
		RunE: func(cmd *cobra.Command, args []string) error {
			what, ref := args[0], args[1]
			switch what {
			case "manifest", "values", "schema", "readme":
			default:
				return fmt.Errorf("unknown item %q (want manifest, values, schema or readme)", what)
			}
			sp, err := g.showPackage(cmd.Context(), ref, version)
			if err != nil {
				return err
			}
			defer sp.close()
			var out []byte
			switch what {
			case "manifest":
				if output == "json" {
					out, err = json.MarshalIndent(sp.Manifest, "", "  ")
					out = append(out, '\n')
				} else {
					var buf bytes.Buffer
					enc := yaml.NewEncoder(&buf)
					enc.SetIndent(2)
					err = enc.Encode(sp.Manifest)
					out = buf.Bytes()
				}
			case "schema", "values":
				var sch []byte
				if sch, _, err = sp.schema(); err != nil {
					return err
				}
				if sch == nil {
					return fmt.Errorf("%s has no values schema (%s package)", sp.Ref, sp.Manifest.Spec.Type)
				}
				out = sch
				if what == "values" {
					out, err = jsonschema.ValuesYAML(sch, schemaURL)
				}
			case "readme":
				if out, err = sp.readme(); err == nil && out == nil {
					return fmt.Errorf("%s has no README", sp.Ref)
				}
			}
			if err != nil {
				return err
			}
			_, err = g.out.Write(out)
			return err
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "version constraint for a reference without a tag")
	cmd.Flags().StringVarP(&output, "output", "o", "yaml", "manifest format: yaml or json")
	cmd.Flags().StringVar(&schemaURL, "schema-url", "values.schema.json",
		"schema location for the values.yaml modeline (save it with: piri show schema <package> > values.schema.json); empty to omit")
	return cmd
}
