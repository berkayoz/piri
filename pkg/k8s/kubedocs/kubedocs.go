// Package kubedocs embeds the field descriptions of the Kubernetes types in
// pkg/k8s/kubedata. They are about 7× the size of the type bundles and only
// tooling shows them, so they live in their own package: the piri binary
// doesn't import it, the language server (cmd/piri-lsp) does.
// Regenerate with `make gen-types`.
package kubedocs

import (
	"embed"
	"fmt"
	"sync"

	"piri.dev/piri/pkg/k8s/types"
)

//go:embed *.json.gz
var dataFS embed.FS

var (
	mu      sync.Mutex
	bundles = map[string]*types.DocBundle{}
)

// Load returns the docs bundle for a minor version such as "1.34".
func Load(minor string) (*types.DocBundle, error) {
	mu.Lock()
	defer mu.Unlock()
	if b, ok := bundles[minor]; ok {
		return b, nil
	}
	f, err := dataFS.Open(minor + ".json.gz")
	if err != nil {
		return nil, fmt.Errorf("no Kubernetes %s docs bundled", minor)
	}
	defer f.Close()
	b, err := types.DecodeDocs(f)
	if err != nil {
		return nil, fmt.Errorf("decoding Kubernetes %s docs: %w", minor, err)
	}
	bundles[minor] = b
	return b, nil
}
