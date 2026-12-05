// Package cli implements the piri command line.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/kube"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/resolve"
)

// Exit codes (docs/09-cli.md#exit-codes).
const (
	ExitOK     = 0
	ExitError  = 1
	ExitPolicy = 3
)

type globals struct {
	debug bool
	out   io.Writer
	err   io.Writer
	in    io.Reader

	cacheDir       string
	registryConfig string
	plainHTTP      []string

	kubeconfig  string
	kubeContext string

	res  *resolve.Resolver
	kube *kube.Client
}

// resolver is the process-wide package resolver: one cache, one set of
// registry credentials.
func (g *globals) resolver() *resolve.Resolver {
	if g.res == nil {
		g.res = &resolve.Resolver{
			CacheDir: g.cacheDir,
			Registry: registry.Options{ConfigFile: g.registryConfig, PlainHTTP: g.plainHTTP},
			Resolved: func(from string, to registry.Ref) {
				fmt.Fprintf(g.err, "resolved %s to %s\n", from, to)
			},
		}
	}
	return g.res
}

// store is the registry store behind the resolver.
func (g *globals) store() (*registry.Store, error) { return g.resolver().RegistryStore() }

// exitError carries a specific exit code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }

// Execute runs the CLI and returns the process exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	return ExecuteIO(args, os.Stdin, stdout, stderr)
}

// ExecuteIO is Execute with a given stdin.
func ExecuteIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	g := &globals{in: stdin, out: stdout, err: stderr}
	root := &cobra.Command{
		Use:           "piri",
		Short:         "Kubernetes packages written in Starlark",
		Long:          "piri renders Kubernetes packages written in Starlark into typed, validated objects.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Version,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(args)
	pf := root.PersistentFlags()
	pf.BoolVar(&g.debug, "debug", false, "verbose output, including Starlark print()")
	pf.StringVar(&g.cacheDir, "cache-dir", "", "package cache directory (default $XDG_CACHE_HOME/piri)")
	pf.StringVar(&g.registryConfig, "registry-config", "", "registry credentials file (default: Docker config and credential helpers)")
	pf.StringSliceVar(&g.plainHTTP, "plain-http", nil, "registries (host[:port]) to reach over plain HTTP, for local test registries")
	pf.StringVar(&g.kubeconfig, "kubeconfig", "", "kubeconfig file (default: $KUBECONFIG or ~/.kube/config)")
	pf.StringVar(&g.kubeContext, "context", "", "kubeconfig context")
	root.AddCommand(newRenderCmd(g), newLintCmd(g), newTestCmd(g), newFmtCmd(g), newInitCmd(g),
		newPackageCmd(g), newPushCmd(g), newPullCmd(g), newShowCmd(g), newDepsCmd(g), newLoginCmd(g), newLogoutCmd(g),
		newVersionCmd(g))
	root.AddCommand(newSchemaCmd(g), newStarlarkHostCmd(g))
	root.AddCommand(newApplyCmd(g), newDiffCmd(g), newRollbackCmd(g), newUninstallCmd(g), newListCmd(g), newStatusCmd(g),
		newHistoryCmd(g), newGetCmd(g), newUnlockCmd(g), newKubeProfileCmd(g))

	if err := root.Execute(); err != nil {
		fmt.Fprintln(stderr, err)
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		if isPolicyError(err) {
			return ExitPolicy
		}
		return ExitError
	}
	return ExitOK
}

func newVersionCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the piri version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(g.out, version.Version)
			return nil
		},
	}
}

func warn(g *globals, ws []*diag.Diagnostic) {
	for _, w := range ws {
		fmt.Fprintln(g.err, w.Format())
	}
}

// isPolicyError reports whether err consists only of policy violations.
func isPolicyError(err error) bool {
	l := diag.Wrap("", err)
	if len(l) == 0 {
		return false
	}
	for _, d := range l {
		if d.Stage != "policy" {
			return false
		}
	}
	return true
}
