package cli

import (
	"path/filepath"

	"go.starlark.net/syntax/format"

	"piri.dev/piri/pkg/eval"
)

// Format formats a package file the way `piri fmt` does: piri.yaml with
// its key order, .star files as buildifier formats .bzl files (with the
// formatter of the starlark-go fork, which keeps the string literals of
// type expressions). It reports false when the file is of neither kind.
func Format(path string, data []byte) ([]byte, bool, error) {
	switch {
	case filepath.Base(path) == "piri.yaml":
		out, err := formatManifest(data)
		return out, true, err
	case filepath.Ext(path) == ".star":
		out, err := format.Source(path, data, eval.FileOptions)
		return out, true, err
	}
	return nil, false, nil
}
