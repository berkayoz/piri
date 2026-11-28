// Package kubedata embeds the generated Kubernetes type bundles.
// Regenerate with `make gen-types`.
package kubedata

import (
	"embed"
	"fmt"
	"sort"
	"strings"
	"sync"

	"piri.dev/piri/pkg/k8s/types"
)

//go:embed *.json.gz
var dataFS embed.FS

var (
	mu      sync.Mutex
	bundles = map[string]*types.Bundle{}
)

// Available lists the embedded Kubernetes minor versions (e.g. "1.34").
func Available() []string {
	ents, _ := dataFS.ReadDir(".")
	var out []string
	for _, e := range ents {
		out = append(out, strings.TrimSuffix(e.Name(), ".json.gz"))
	}
	// Sort numerically, so 1.100 comes after 1.99.
	sort.Slice(out, func(i, j int) bool { return minorLess(out[i], out[j]) })
	return out
}

func minorLess(a, b string) bool {
	var am, an, bm, bn int
	fmt.Sscanf(a, "%d.%d", &am, &an)
	fmt.Sscanf(b, "%d.%d", &bm, &bn)
	if am != bm {
		return am < bm
	}
	return an < bn
}

// Load returns the embedded bundle for a minor version such as "1.34".
func Load(minor string) (*types.Bundle, error) {
	mu.Lock()
	defer mu.Unlock()
	if b, ok := bundles[minor]; ok {
		return b, nil
	}
	f, err := dataFS.Open(minor + ".json.gz")
	if err != nil {
		return nil, fmt.Errorf("no Kubernetes %s types bundled (available: %s)", minor, strings.Join(Available(), ", "))
	}
	defer f.Close()
	b, err := types.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decoding Kubernetes %s types: %w", minor, err)
	}
	bundles[minor] = b
	return b, nil
}
