package cli

import (
	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/render"
)

func newSchemaCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Work with a package's values schema",
	}
	cmd.AddCommand(newSchemaExportCmd(g))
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
