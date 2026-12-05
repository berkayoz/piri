package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/starproject"
)

func newProjectCmd(g *globals) *cobra.Command {
	var quiet bool
	cmd := &cobra.Command{
		Use:   "project [package-dir]",
		Short: "Write the files editors and Starlark tools use to understand a package",
		Long: `project writes starlark-project.json in the package and the files it refers to:
interface files (.stari) that declare piri's types and predeclared names
(.piri/types, and @k8s and @std in the user cache), and JSON Schemas of the
package's values (.piri/schema). The starlark-go language server
(starlark-lsp) and its check command read them, and run piri project again
when piri.yaml, piri.lock, the schema or the CRDs change.

Values files can use the schemas with a modeline, for example in
tests/values/*.yaml:

    # yaml-language-server: $schema=../../.piri/schema/values.schema.json

values.partial.schema.json is for layers (a Release file's spec.valuesFiles),
and release.schema.json for Release files of the package.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			abs, err := filepath.Abs(dir)
			if err != nil {
				return err
			}
			var command []string
			if exe, err := os.Executable(); err == nil {
				command = []string{exe, "project", "--quiet", abs}
			}
			res, err := starproject.Write(cmd.Context(), starproject.Options{
				Package:  abs,
				Resolver: g.resolver(),
				CacheDir: projectCacheDir(g),
				Command:  command,
			})
			if err != nil {
				return err
			}
			if !quiet {
				fmt.Fprintf(g.out, "wrote %s and %d files in %s\n", res.ProjectFile, len(res.Files), filepath.Join(abs, starproject.Dir))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print nothing on success")
	return cmd
}

// projectCacheDir is where piri project writes the files packages share:
// editor/ in piri's cache directory, if one is set.
func projectCacheDir(g *globals) string {
	if g.cacheDir == "" {
		return ""
	}
	return filepath.Join(g.cacheDir, "editor")
}
