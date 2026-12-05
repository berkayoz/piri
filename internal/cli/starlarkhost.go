package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"go.starlark.net/hostapi"

	"piri.dev/piri/pkg/starhost"
)

// starlarkHostCmd is the name of the driver command, which the manifest
// names: it doesn't change.
const starlarkHostCmd = "starlark-host"

func newStarlarkHostCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   starlarkHostCmd,
		Short: "Describe a package to the Starlark language server (run by starlark-lsp)",
		Long: `starlark-host is piri's driver for starlark-lsp, the language server of the
starlark-go fork piri is built on, and for its check command. Register it once
with piri starlark-host install; starlark-lsp then runs it for every package
(a directory with a piri.yaml) whose Starlark files it checks.

Run without a subcommand, it reads a request naming a package directory on
standard input and writes the package's description on standard output: how
the package's load() labels resolve (//, @k8s, @std, @crd and dependencies),
which names each file has predeclared (ctx, Ctx, Values, T, ...), and the
interface files (.stari) that declare piri's types. It writes the interface
files into editor/ in piri's cache directory, never into the package, and
never contacts a registry: a dependency that isn't in the cache is reported
on piri.yaml, with the command that fetches it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return hostapi.Serve(cmd.Context(), g.in, g.out, starhost.Handler(starhost.Options{CacheDir: g.cacheDir}))
		},
	}
	cmd.AddCommand(newStarlarkHostInstallCmd(g), newStarlarkHostUninstallCmd(g))
	return cmd
}

// manifestDirFlag adds --dir, the manifest directory.
func manifestDirFlag(cmd *cobra.Command, dir *string) {
	cmd.Flags().StringVar(dir, "dir", "", "manifest directory (default: the user's, such as ~/.config/starlark/hosts)")
}

func manifestDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	return hostapi.UserManifestDir()
}

func newStarlarkHostInstallCmd(g *globals) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Register piri with starlark-lsp",
		Long: `install writes piri's host manifest, piri.json, into the manifest directory of
starlark-lsp: it names piri.yaml as the marker of piri's packages, and this
piri executable, with --cache-dir if given, as the driver. Run it again after
moving piri.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			args := []string{exe}
			if g.cacheDir != "" {
				abs, err := filepath.Abs(g.cacheDir)
				if err != nil {
					return err
				}
				args = append(args, "--cache-dir", abs)
			}
			args = append(args, starlarkHostCmd)
			d, err := manifestDir(dir)
			if err != nil {
				return err
			}
			name, err := starhost.Manifest(args).Write(d)
			if err != nil {
				return err
			}
			fmt.Fprintf(g.out, "wrote %s\n", name)
			return nil
		},
	}
	manifestDirFlag(cmd, &dir)
	return cmd
}

func newStarlarkHostUninstallCmd(g *globals) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove piri's registration with starlark-lsp",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := manifestDir(dir)
			if err != nil {
				return err
			}
			name := filepath.Join(d, starhost.Name+".json")
			if err := os.Remove(name); errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(g.out, "%s does not exist\n", name)
				return nil
			} else if err != nil {
				return err
			}
			fmt.Fprintf(g.out, "removed %s\n", name)
			return nil
		},
	}
	manifestDirFlag(cmd, &dir)
	return cmd
}
