package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/transform"
)

// inputDigest hashes the render inputs. Package files under tests/ are
// excluded, as they are from published packages (docs/03 "Layout").
func inputDigest(tree *resolve.Node, vals map[string]any, rel eval.Release, prof *profile.Profile, ts []transform.Transform) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "piri %s\n", version.Version)
	err := tree.Walk(func(n *resolve.Node) error {
		fmt.Fprintf(h, "package %q\n", n.Path)
		return hashFiles(h, n.Pkg)
	})
	if err != nil {
		return "", err
	}
	v, err := canon.JSON(vals)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(h, "values %d\n%s", len(v), v)
	fmt.Fprintf(h, "release %q %q\n", rel.Name, rel.Namespace)
	fmt.Fprintf(h, "kube %q\n", prof.Version.String())
	for _, a := range prof.APIs() {
		fmt.Fprintf(h, "api %q\n", a)
	}
	if len(ts) > 0 {
		// Transforms (with embedded Starlark sources) change the output.
		t, err := json.Marshal(ts)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "transforms %d\n%s", len(t), t)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// hashFiles hashes a package's files, except tests/ and the project file
// piri project writes.
func hashFiles(h io.Writer, pkg *pkgsrc.Package) error {
	files, err := pkg.Walk()
	if err != nil {
		return err
	}
	for _, f := range files {
		if strings.HasPrefix(f, "tests/") || f == "starlark-project.json" {
			continue
		}
		fh := sha256.New()
		if _, err := pkg.Copy(f, fh); err != nil {
			return err
		}
		fmt.Fprintf(h, "file %q %x\n", f, fh.Sum(nil))
	}
	return nil
}
