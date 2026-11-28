// Package jsonschema works with exported values schemas (JSON Schema
// 2020-12, see schema.ExportJSON) without evaluating package code:
// comparing two versions for breaking changes (docs/03 "Versioning
// guidance", piri lint --against) and generating a commented values.yaml
// (docs/05, piri show values).
package jsonschema

import (
	"fmt"
	"strings"

	"piri.dev/piri/pkg/values"
)

// node is a resolved schema node.
type node = map[string]any

// doc is a decoded JSON Schema document.
type doc struct{ root any }

func parse(data []byte) (*doc, error) {
	v, err := values.FromJSON(data)
	if err != nil {
		return nil, fmt.Errorf("invalid JSON Schema: %v", err)
	}
	return &doc{root: v}, nil
}

// resolve follows local $refs. Sibling keywords of a $ref override the
// target's (2020-12 allows siblings; exported schemas put description and
// default next to $ref). It returns the resolved node and the last
// reference followed ("" if none). Boolean schemas become {} (true) or
// {"not": {}} (false).
func (d *doc) resolve(v any) (node, string) {
	ref := ""
	for i := 0; i < 64; i++ {
		switch x := v.(type) {
		case bool:
			if x {
				return node{}, ref
			}
			return node{"not": node{}}, ref
		case map[string]any:
			r, ok := x["$ref"].(string)
			if !ok || (r != "#" && !strings.HasPrefix(r, "#/")) {
				return x, ref
			}
			target := d.lookup(r[1:])
			if target == nil {
				return x, ref
			}
			tn, _ := d.resolve(target)
			merged := node{}
			for k, e := range tn {
				merged[k] = e
			}
			for k, e := range x {
				if k != "$ref" {
					merged[k] = e
				}
			}
			return merged, r
		default:
			return node{}, ref
		}
	}
	return node{}, ref
}

func (d *doc) lookup(ptr string) any {
	cur := d.root
	if ptr == "" {
		return cur
	}
	for _, tok := range strings.Split(ptr[1:], "/") {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[tok]; !ok {
			return nil
		}
	}
	return cur
}

// types returns the JSON types a node accepts, or nil for any.
func types(n node) []string {
	switch t := n["type"].(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	if _, ok := n["properties"]; ok {
		return []string{"object"}
	}
	if _, ok := n["items"]; ok {
		return []string{"array"}
	}
	return nil
}

func enumOf(n node) ([]any, bool) {
	if e, ok := n["enum"].([]any); ok {
		return e, true
	}
	if c, ok := n["const"]; ok {
		return []any{c}, true
	}
	return nil, false
}

func requiredSet(n node) map[string]bool {
	out := map[string]bool{}
	if r, ok := n["required"].([]any); ok {
		for _, e := range r {
			if s, ok := e.(string); ok {
				out[s] = true
			}
		}
	}
	return out
}

func props(n node) map[string]any {
	p, _ := n["properties"].(map[string]any)
	return p
}
