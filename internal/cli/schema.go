package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/schema"
)

func newSchemaCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Work with a package's values schema",
	}
	cmd.AddCommand(newSchemaExportCmd(g), newSchemaWriteCmd(g))
	return cmd
}

func newSchemaExportCmd(g *globals) *cobra.Command {
	var kubeVersion, profileFile string
	cmd := &cobra.Command{
		Use:   "export [pkg]",
		Short: "Print the values schema as JSON Schema 2020-12",
		Long: "Print the package's values schema as JSON Schema 2020-12, as piri push stores it in the package's schema layer.\n" +
			"s.k8s() and s.crd() values embed the types of the target Kubernetes version (default: the package's defaultProfile).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			req := render.Request{Package: dir, KubeVersion: kubeVersion, ProfileFile: profileFile, Resolver: g.resolver()}
			if g.debug {
				req.Debug = g.err
			}
			out, err := render.ExportSchema(req)
			if err != nil {
				return err
			}
			_, err = g.out.Write(out)
			return err
		},
	}
	cmd.Flags().StringVar(&kubeVersion, "kube-version", "", "Kubernetes version whose types s.k8s() embeds (default: package defaultProfile)")
	cmd.Flags().StringVar(&profileFile, "profile", "", "kube profile file (kind: KubeProfile); replaces --kube-version")
	return cmd
}

// schemaDir is where piri schema write writes by default, in the
// package; the scaffold's values files name it in their modelines.
const schemaDir = ".piri/schema"

func newSchemaWriteCmd(g *globals) *cobra.Command {
	var kubeVersion, profileFile, dir string
	cmd := &cobra.Command{
		Use:   "write [pkg]",
		Short: "Write the values JSON Schemas for editors",
		Long: `Write the JSON Schemas of the package's values into a directory (default
.piri/schema in the package, which .gitignore leaves out), for editors' YAML
support: values.schema.json for values files and test cases,
values.partial.schema.json for layers (a Release file's spec.valuesFiles), and
release.schema.json for Release files of the package. Values files use them
through yaml-language-server with a modeline, for example in
tests/values/*.yaml:

    # yaml-language-server: $schema=../../.piri/schema/values.schema.json

Run it again when the schema changes.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pkg := argDir(args)
			req := render.Request{Package: pkg, KubeVersion: kubeVersion, ProfileFile: profileFile, Resolver: g.resolver()}
			if g.debug {
				req.Debug = g.err
			}
			full, err := render.ExportSchema(req)
			if err != nil {
				return err
			}
			partial, err := schema.PartialJSON(full)
			if err != nil {
				return err
			}
			out := dir
			if out == "" {
				out = filepath.Join(pkg, filepath.FromSlash(schemaDir))
			}
			if err := os.MkdirAll(out, 0o755); err != nil {
				return err
			}
			files := []struct {
				name string
				data []byte
			}{
				{"values.schema.json", full},
				{"values.partial.schema.json", partial},
				{"release.schema.json", schema.ReleaseJSON("values.schema.json", "values.partial.schema.json")},
			}
			for _, f := range files {
				if err := os.WriteFile(filepath.Join(out, f.name), f.data, 0o644); err != nil {
					return err
				}
			}
			fmt.Fprintf(g.out, "wrote %d schemas in %s\n", len(files), out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&dir, "dir", "d", "", "output directory (default: .piri/schema in the package)")
	cmd.Flags().StringVar(&kubeVersion, "kube-version", "", "Kubernetes version whose types s.k8s() embeds (default: package defaultProfile)")
	cmd.Flags().StringVar(&profileFile, "profile", "", "kube profile file (kind: KubeProfile); replaces --kube-version")
	return cmd
}
