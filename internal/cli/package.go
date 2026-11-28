package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/resolve"
)

func newPackageCmd(g *globals) *cobra.Command {
	var outDir string
	cmd := &cobra.Command{
		Use:   "package [package-dir]",
		Short: "Build a reproducible package archive (.piri.tgz)",
		Long: `Build a reproducible package archive. Identical sources give a
byte-identical archive: entries are sorted, mtimes are 0 (or
SOURCE_DATE_EPOCH), owners are 0 and modes are 0644/0755. tests/,
dot-directories and files matched by .piriignore are left out.`,
		Example: `  piri package ./myapp            # -> ./myapp-1.4.0.piri.tgz
  piri package ./myapp -d out/`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			a, m, err := buildArchive(dir)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				return err
			}
			out := filepath.Join(outDir, archive.FileName(m.Name, m.Version))
			if err := os.WriteFile(out, a.Data, 0o644); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "%s\n%s\n", out, a.Digest)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outDir, "destination", "d", ".", "directory to write the archive to")
	return cmd
}

type nameVersion struct{ Name, Version string }

// buildArchive packages a directory, after the checks every packaging
// command shares (lockfile up to date).
func buildArchive(dir string) (*archive.Archive, nameVersion, error) {
	// docs/03: packaging uses only the lockfile, which must be current.
	if err := resolve.CheckLock(dir); err != nil {
		return nil, nameVersion{}, err
	}
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		return nil, nameVersion{}, err
	}
	defer pkg.Close()
	a, err := archive.Build(pkg, archive.Options{})
	if err != nil {
		return nil, nameVersion{}, err
	}
	m := pkg.Manifest.Metadata
	return a, nameVersion{m.Name, m.Version}, nil
}
