package cli

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	ptest "piri.dev/piri/pkg/testing"
)

//go:embed all:scaffold
var scaffoldFS embed.FS

var pkgNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func newInitCmd(g *globals) *cobra.Command {
	var (
		library bool
		name    string
	)
	cmd := &cobra.Command{
		Use:   "init <dir>",
		Short: "Create a new package",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := args[0]
			if name == "" {
				abs, err := filepath.Abs(dir)
				if err != nil {
					return err
				}
				name = strings.ToLower(filepath.Base(abs))
			}
			if !pkgNameRe.MatchString(name) || len(name) > 53 {
				return fmt.Errorf("package name %q must be a DNS-1123 label (use --name)", name)
			}
			if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
				return fmt.Errorf("%s already exists and is not empty", dir)
			}
			kind := "app"
			if library {
				kind = "library"
			}
			root := path.Join("scaffold", kind)
			err := fs.WalkDir(scaffoldFS, root, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := scaffoldFS.ReadFile(p)
				if err != nil {
					return err
				}
				dst := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(p, root+"/")))
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return err
				}
				return os.WriteFile(dst, []byte(strings.ReplaceAll(string(data), "__NAME__", name)), 0o644)
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(g.out, "Created %s package %q in %s\n", kind, name, dir)
			if !library {
				// Write the snapshots of the scaffolded cases, so piri test
				// passes on a fresh package.
				sum, err := ptest.Run(ptest.Options{Dir: dir, Update: true})
				if err != nil {
					return err
				}
				if sum.Failed > 0 {
					return fmt.Errorf("the scaffolded tests fail; please report this as a bug")
				}
				fmt.Fprintf(g.out, "Next: piri render %s, piri test %s\n", dir, dir)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&library, "library", false, "create a library package")
	cmd.Flags().StringVar(&name, "name", "", "package name (default: directory name)")
	return cmd
}
