package cli

import (
	"fmt"
	"regexp"

	"github.com/spf13/cobra"

	ptest "piri.dev/piri/pkg/testing"
)

func newTestCmd(g *globals) *cobra.Command {
	var (
		f            renderFlags
		update       bool
		run          string
		kubeVersions []string
	)
	cmd := &cobra.Command{
		Use:   "test [package-dir]",
		Short: "Run a package's snapshot cases and Starlark tests (no cluster access)",
		Long: `test renders every tests/values/*.yaml case and compares it with
tests/snapshots/<case>.yaml, and runs the test_* functions of tests/*_test.star.
Everything runs against each bundled Kubernetes version within spec.kube.versions,
unless --kube-versions is given.`,
		Example: `  piri test ./myapp
  piri test ./myapp --update-snapshots
  piri test ./myapp --run 'main_test.star:test_ingress' --kube-versions 1.34,1.37`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			base, err := f.request(g, dir)
			if err != nil {
				return err
			}
			opts := ptest.Options{Dir: dir, KubeVersions: kubeVersions, Update: update, Base: base, Out: g.out}
			if f.kubeVersion != "" {
				return fmt.Errorf("use --kube-versions with piri test")
			}
			if run != "" {
				re, err := regexp.Compile(run)
				if err != nil {
					return fmt.Errorf("--run: %v", err)
				}
				opts.Run = re
			}
			sum, err := ptest.Run(opts)
			if err != nil {
				return err
			}
			for _, u := range sum.Updated {
				fmt.Fprintf(g.out, "updated %s\n", u)
			}
			fmt.Fprintf(g.out, "test: %d passed, %d failed\n", sum.Passed, sum.Failed)
			if sum.Failed > 0 {
				return &exitError{code: ExitError, err: fmt.Errorf("tests failed")}
			}
			return nil
		},
	}
	f.register(cmd.Flags(), false)
	cmd.Flags().BoolVar(&update, "update-snapshots", false, "rewrite snapshots instead of comparing them")
	cmd.Flags().StringVar(&run, "run", "", "only run cases and tests matching this regular expression (values/<case>, <file>:<test>)")
	cmd.Flags().StringSliceVar(&kubeVersions, "kube-versions", nil, "Kubernetes minors to test against (default: every bundled minor in spec.kube.versions)")
	return cmd
}
