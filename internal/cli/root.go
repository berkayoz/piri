// Package cli implements the piri command line.
package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/diag"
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
}

// exitError carries a specific exit code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }

// Execute runs the CLI and returns the process exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	g := &globals{out: stdout, err: stderr}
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
	root.PersistentFlags().BoolVar(&g.debug, "debug", false, "verbose output, including Starlark print()")
	root.AddCommand(newRenderCmd(g), newLintCmd(g), newTestCmd(g), newFmtCmd(g), newInitCmd(g), newVersionCmd(g))
	root.AddCommand(newSchemaCmd(g))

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
