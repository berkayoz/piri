package cli

import (
	"path/filepath"

	"github.com/spf13/pflag"

	"piri.dev/piri/pkg/diag"
)

// LintFinding is one finding of Lint. File names the package file a
// finding without a source location is about, if any.
type LintFinding struct {
	*diag.Diagnostic
	File string
}

// Lint runs the checks of `piri lint` on the package in dir, with the
// default flags, and returns its findings, errors first. It is the entry
// point of the language server (cmd/piri-lsp), which isn't part of the
// CLI.
func Lint(dir string) []LintFinding {
	var f renderFlags
	f.register(pflag.NewFlagSet("lint", pflag.ContinueOnError), false)
	g := &globals{}
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	r := lintPackage(g, &f, dir)
	r.errors, r.warnings = groupByVersion(r.errors), groupByVersion(r.warnings)
	var out []LintFinding
	for _, d := range append(r.errors, r.warnings...) {
		out = append(out, LintFinding{Diagnostic: d, File: r.files[d]})
	}
	return out
}
