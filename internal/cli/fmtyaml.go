package cli

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// manifestKeyOrder is the canonical key order of piri.yaml, as in
// docs/03-packages.md. Unknown keys keep their relative order after these.
var manifestKeyOrder = map[string][]string{
	"":                       {"apiVersion", "kind", "metadata", "spec"},
	"metadata":               {"name", "version", "description", "home", "sources", "license", "maintainers", "keywords", "icon"},
	"metadata.maintainers.":  {"name", "email", "url"},
	"spec":                   {"type", "appVersion", "entrypoint", "piriVersion", "multiNamespace", "kube", "values", "crds", "dependencies"},
	"spec.kube":              {"versions", "defaultProfile"},
	"spec.values":            {"schema"},
	"spec.crds":              {"install", "typesOnly"},
	"spec.dependencies.":     {"name", "ref", "helm", "path", "version"},
	"spec.dependencies.helm": {"repo", "chart", "allowNondeterministic"},
}

// formatManifest formats piri.yaml: canonical key order, two-space
// indentation, comments and scalar styles preserved. The result is checked
// to decode to the same data with the same comments; otherwise it refuses.
func formatManifest(data []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, fmt.Errorf("piri.yaml must contain exactly one YAML document")
	}
	reorder(doc.Content[0], "")
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	enc.Close()
	out := buf.Bytes()

	var before, after any
	if err := yaml.Unmarshal(data, &before); err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(out, &after); err != nil || !reflect.DeepEqual(before, after) {
		return nil, fmt.Errorf("piri.yaml cannot be formatted without changing its meaning; format it by hand")
	}
	var a, b yaml.Node
	_ = yaml.Unmarshal(data, &a)
	_ = yaml.Unmarshal(out, &b)
	if ca, cb := comments(&a), comments(&b); !reflect.DeepEqual(ca, cb) {
		return nil, fmt.Errorf("piri.yaml cannot be formatted without moving or dropping comments; format it by hand")
	}
	return out, nil
}

func reorder(n *yaml.Node, path string) {
	switch n.Kind {
	case yaml.MappingNode:
		order := manifestKeyOrder[path]
		rank := func(k string) int {
			for i, o := range order {
				if o == k {
					return i
				}
			}
			return len(order)
		}
		type pair struct{ k, v *yaml.Node }
		pairs := make([]pair, 0, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			pairs = append(pairs, pair{n.Content[i], n.Content[i+1]})
		}
		// A comment above the first key belongs to the block, not the key.
		var lead string
		if len(pairs) > 0 {
			lead, pairs[0].k.HeadComment = pairs[0].k.HeadComment, ""
		}
		// Stable insertion sort by rank keeps unknown keys in place relative to each other.
		for i := 1; i < len(pairs); i++ {
			for j := i; j > 0 && rank(pairs[j].k.Value) < rank(pairs[j-1].k.Value); j-- {
				pairs[j], pairs[j-1] = pairs[j-1], pairs[j]
			}
		}
		if lead != "" {
			pairs[0].k.HeadComment = strings.TrimSpace(lead + "\n" + pairs[0].k.HeadComment)
		}
		n.Content = n.Content[:0]
		for _, p := range pairs {
			child := p.k.Value
			if path != "" {
				child = path + "." + child
			}
			reorder(p.v, child)
			n.Content = append(n.Content, p.k, p.v)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			reorder(c, path+".")
		}
	}
}

// comments lists every comment in a document, in a canonical order.
func comments(n *yaml.Node) []string {
	var out []string
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
			for _, line := range strings.Split(c, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					out = append(out, line)
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	// Reordering keys moves comments with their keys, so compare as a multiset.
	sort.Strings(out)
	return out
}

// formatManifestFile formats a piri.yaml, writing it back if write is set.
func formatManifestFile(path string, write bool) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	out, err := formatManifest(data)
	if err != nil {
		return false, fmt.Errorf("%s: %v", path, err)
	}
	if bytes.Equal(out, data) {
		return false, nil
	}
	if write {
		if err := os.WriteFile(path, out, 0o644); err != nil {
			return false, err
		}
	}
	return true, nil
}
