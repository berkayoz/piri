// Package kubedocs embeds the field descriptions of the Kubernetes types in
// pkg/k8s/kubedata. They are the docs of the record types of Kubernetes
// objects (pkg/k8s/typed), which the interface files piri writes for
// editors carry as docstrings.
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
