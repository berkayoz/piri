package cli

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"github.com/spf13/cobra"
)

func newFmtCmd(g *globals) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "fmt [paths...]",
		Short: "Format Starlark files (buildifier style) and piri.yaml manifests",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				args = []string{"."}
			}
			var files []string
			for _, a := range args {
				st, err := os.Stat(a)
				if err != nil {
					return err
				}
				if !st.IsDir() {
					files = append(files, a)
					continue
				}
				err = filepath.WalkDir(a, func(p string, d fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if d.IsDir() && p != a && strings.HasPrefix(d.Name(), ".") {
						return filepath.SkipDir
					}
					if !d.IsDir() && (strings.HasSuffix(p, ".star") || d.Name() == "piri.yaml") {
						files = append(files, p)
					}
					return nil
				})
				if err != nil {
					return err
				}
			}
			var unformatted []string
			for _, f := range files {
				format := formatFile
				if filepath.Base(f) == "piri.yaml" {
					format = formatManifestFile
				}
				changed, err := format(f, !check)
				if err != nil {
					return err
				}
				if changed {
					unformatted = append(unformatted, f)
					fmt.Fprintln(g.out, f)
				}
			}
			if check && len(unformatted) > 0 {
				return &exitError{code: ExitError, err: fmt.Errorf("%d file(s) need formatting", len(unformatted))}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "list unformatted files and fail instead of rewriting")
	return cmd
}

// formatFile formats one Starlark file, writing it back if write is set.
// It reports whether the formatted output differs from the file.
func formatFile(path string, write bool) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	f, err := build.ParseDefault(path, data)
	if err != nil {
		return false, err
	}
	out := build.Format(f)
	if bytes.Equal(out, data) {
		return false, nil
	}
	if write {
		if err := os.WriteFile(path, out, 0o644); err != nil {
			return false, err
		}
	}
	return true, nil
}
