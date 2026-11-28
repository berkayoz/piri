package jsonschema

import (
	"fmt"
	"sort"
	"strings"

	"piri.dev/piri/pkg/render/canon"
)

// ValuesYAML generates the commented values.yaml that `piri show values`
// prints (docs/05 "Sources and precedence"): every value with its default,
// its doc as comments, and values without a default commented out. The
// first line is a yaml-language-server modeline pointing at schemaURL (the
// exported JSON Schema), for editor validation and completion; it is left
// out when schemaURL is empty.
//
// Objects with properties are expanded. Kubernetes and CRD types (s.k8s,
// s.crd) and maps are shown with their default only. Sensitive values never
// show their default.
func ValuesYAML(jsonSchema []byte, schemaURL string) ([]byte, error) {
	d, err := parse(jsonSchema)
	if err != nil {
		return nil, err
	}
	g := &gen{doc: d}
	if schemaURL != "" {
		g.line(0, "# yaml-language-server: $schema="+schemaURL)
		g.line(0, "")
	}
	root, _ := d.resolve(d.root)
	dflt, _ := root["default"].(map[string]any)
	if !g.object(root, 0, dflt, 0) {
		g.line(0, "{}")
	}
	return []byte(g.b.String()), nil
}

type gen struct {
	doc *doc
	b   strings.Builder
}

func (g *gen) line(indent int, s string) {
	g.b.WriteString(strings.Repeat(" ", indent))
	g.b.WriteString(s)
	g.b.WriteByte('\n')
}

func (g *gen) comment(indent int, text string) {
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if l = strings.TrimRight(l, " "); l == "" {
			g.line(indent, "#")
		} else {
			g.line(indent, "# "+l)
		}
	}
}

// expandable reports whether a node is shown field by field.
func expandable(n node) bool {
	if _, k8s := n["x-piri-k8s-type"]; k8s {
		return false
	}
	_, ok := n["properties"].(map[string]any)
	return ok
}

// object writes the properties of n. dflt is the enclosing default for
// this object (an s.object default), which overrides property defaults.
// It reports whether anything was written.
func (g *gen) object(n node, indent int, dflt map[string]any, depth int) bool {
	ps := props(n)
	if len(ps) == 0 {
		return false
	}
	req := requiredSet(n)
	keys := make([]string, 0, len(ps))
	for k := range ps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		c, _ := g.doc.resolve(ps[k])
		if depth == 0 && i > 0 {
			g.line(0, "")
		}
		if desc, ok := c["description"].(string); ok && desc != "" {
			g.comment(indent, desc)
		}
		if c["deprecated"] == true {
			msg, _ := c["x-piri-deprecated"].(string)
			if msg == "" {
				msg = "this value is deprecated"
			}
			g.comment(indent, "Deprecated: "+msg)
		}
		if e, ok := enumOf(c); ok && len(e) > 1 {
			g.comment(indent, "One of: "+reprList(e))
		}
		val, has := c["default"]
		if dv, ok := dflt[k]; ok {
			val, has = dv, true
		}
		key := yamlKey(k)
		switch {
		case c["writeOnly"] == true || c["x-piri-sensitive"] == true:
			g.comment(indent, "(sensitive; the default is not shown)")
			g.line(indent, "# "+key+": "+placeholder(c))
		case expandable(c):
			sub, _ := val.(map[string]any)
			g.line(indent, key+":")
			if !g.object(c, indent+2, sub, depth+1) {
				g.line(indent+2, "{}")
			}
		case has:
			g.value(indent, key, val)
		default:
			note := "optional"
			if req[k] {
				note = "required"
			}
			g.comment(indent, "("+note+")")
			g.line(indent, "# "+key+": "+placeholder(c))
		}
	}
	return true
}

// value writes key: v in canonical YAML.
func (g *gen) value(indent int, key string, v any) {
	s, err := canon.YAML(map[string]any{"k": v})
	if err != nil {
		g.line(indent, fmt.Sprintf("%s: %v", key, v))
		return
	}
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	lines[0] = key + strings.TrimPrefix(lines[0], "k")
	for _, l := range lines {
		g.line(indent, l)
	}
}

func placeholder(n node) string {
	if e, ok := enumOf(n); ok && len(e) > 0 {
		return strings.TrimSpace(reprYAML(e[0]))
	}
	t := types(n)
	if len(t) == 0 {
		return "null"
	}
	switch t[0] {
	case "string":
		return `""`
	case "integer", "number":
		return "0"
	case "boolean":
		return "false"
	case "array":
		return "[]"
	case "object":
		return "{}"
	}
	return "null"
}

func reprYAML(v any) string {
	s, err := canon.YAML(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return s
}

// yamlKey quotes keys that YAML would not read back as the same string.
func yamlKey(k string) string {
	s := strings.TrimSpace(reprYAML(k))
	if strings.Contains(s, "\n") {
		return fmt.Sprintf("%q", k)
	}
	return s
}
