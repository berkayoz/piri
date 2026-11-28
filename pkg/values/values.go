// Package values collects values from files and flags, merges them with
// precedence, and records where each value came from.
package values

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Source records where a value was set.
type Source struct {
	File string // file name, or "" for flags
	Line int
	Flag string // e.g. "--set image.tag=1.2"
}

func (s Source) String() string {
	switch {
	case s.Flag != "":
		return s.Flag
	case s.Line > 0:
		return fmt.Sprintf("%s:%d", s.File, s.Line)
	default:
		return s.File
	}
}

// Values is a merged values tree plus provenance for every path that was set.
type Values struct {
	Data map[string]any
	Prov map[string]Source
	// Order records, for each map in Data (keyed by its path, "" for the
	// root), its keys in source order. Go maps have no order, and
	// docs/04 requires ctx.values maps to iterate in merged source order.
	Order map[string][]string
	// Warnings are non-fatal findings from parsing (e.g. ambiguous numbers).
	Warnings []Warning
}

// Warning is a parse-time finding about one value.
type Warning struct {
	Source  Source
	Message string
}

// New returns an empty Values.
func New() *Values {
	return &Values{Data: map[string]any{}, Prov: map[string]Source{}, Order: map[string][]string{}}
}

// OrderedKeys returns the keys of m in the given order; keys missing from
// order follow, sorted.
func OrderedKeys(m map[string]any, order []string) []string {
	out := make([]string, 0, len(m))
	seen := make(map[string]bool, len(m))
	for _, k := range order {
		if _, ok := m[k]; ok && !seen[k] {
			out = append(out, k)
			seen[k] = true
		}
	}
	if len(out) == len(m) {
		return out
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// underPath reports whether p is path or below it.
func underPath(p, path string) bool {
	if path == "" {
		return true
	}
	return p == path || strings.HasPrefix(p, path+".") || strings.HasPrefix(p, path+"[")
}

// CopyOrder copies key orders recorded under path `from` in src to path
// `to` in dst, replacing what dst had under `to`.
func CopyOrder(dst, src map[string][]string, from, to string) {
	for p := range dst {
		if underPath(p, to) {
			delete(dst, p)
		}
	}
	for p, ks := range src {
		if underPath(p, from) {
			dst[to+p[len(from):]] = append([]string(nil), ks...)
		}
	}
}

// SourceOf returns the provenance of path or its nearest ancestor.
func (v *Values) SourceOf(path string) (Source, bool) {
	for p := path; ; {
		if s, ok := v.Prov[p]; ok {
			return s, true
		}
		if p == "" {
			return Source{}, false
		}
		p = parentPath(p)
	}
}

func parentPath(p string) string {
	i := strings.LastIndexAny(p, ".[")
	if i <= 0 {
		return ""
	}
	return p[:i]
}

var identKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// Key appends a map key to a path: .name or ["dotted.key"].
func Key(path, k string) string {
	if identKey.MatchString(k) {
		return path + "." + k
	}
	return path + "[" + strconv.Quote(k) + "]"
}

// Index appends a list index to a path.
func Index(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }

// DisplayPath renders the root path as ".".
func DisplayPath(p string) string {
	if p == "" {
		return "."
	}
	return p
}

// Merge merges src into v: maps merge recursively, lists and scalars are
// replaced, and nil replaces a key with a nil marker that removes it from
// every lower layer (see schema.Apply). Use StripNulls for a tree without
// markers.
func (v *Values) Merge(src *Values) {
	mergeMap(v, v.Data, src, src.Data, "")
}

func mergeMap(dv *Values, dst map[string]any, sv *Values, src map[string]any, path string) {
	for _, k := range OrderedKeys(src, sv.Order[path]) {
		p := Key(path, k)
		s := src[k]
		if s == nil {
			// Keep the null as a marker: the schema stage resolves it
			// (a field resets to its default, a map entry is deleted,
			// including from the default).
			dst[k] = nil
			dv.Order[path] = without(dv.Order[path], k)
			CopyOrder(dv.Order, nil, "", p)
			dv.dropProv(p)
			if src, ok := sv.Prov[p]; ok {
				dv.Prov[p] = src // remember who unset it
			}
			continue
		}
		if sm, ok := s.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				if sp, ok := sv.Prov[p]; ok {
					dv.Prov[p] = sp
				}
				mergeMap(dv, dm, sv, sm, p)
				continue
			}
		}
		if prev, exists := dst[k]; !exists || prev == nil {
			dv.Order[path] = append(dv.Order[path], k)
		}
		dst[k] = deepCopy(s)
		CopyOrder(dv.Order, sv.Order, p, p)
		dv.dropProv(p)
		for sp, src := range sv.Prov {
			if sp == p || strings.HasPrefix(sp, p+".") || strings.HasPrefix(sp, p+"[") {
				dv.Prov[sp] = src
			}
		}
	}
}

func without(xs []string, x string) []string {
	out := xs[:0:0]
	for _, e := range xs {
		if e != x {
			out = append(out, e)
		}
	}
	return out
}

func (v *Values) dropProv(p string) {
	for k := range v.Prov {
		if k == p || strings.HasPrefix(k, p+".") || strings.HasPrefix(k, p+"[") {
			delete(v.Prov, k)
		}
	}
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = deepCopy(e)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

// StripNulls returns a copy of a values tree without nil map entries
// (the markers Merge leaves for null).
func StripNulls(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			if e != nil {
				m[k] = StripNulls(e)
			}
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = StripNulls(e)
		}
		return out
	}
	return v
}

// DeepCopy copies a plain values tree.
func DeepCopy(v any) any { return deepCopy(v) }

// LoadFile reads a YAML or JSON values file.
func LoadFile(path string) (*Values, error) {
	var data []byte
	var err error
	name := path
	if path == "-" {
		data, err = readAllStdin()
		name = "<stdin>"
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	return Parse(name, data)
}

var readAllStdin = func() ([]byte, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(os.Stdin)
	return buf.Bytes(), err
}

// Parse decodes a YAML document into Values with line provenance.
func Parse(name string, data []byte) (*Values, error) {
	v := New()
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return v, nil // empty file
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return v, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: values must be a mapping at the top level", name, root.Line)
	}
	data2, err := fromNode(root, name, "", v.Prov, v.Order)
	if err == nil {
		v.Warnings = leadingZeroWarnings(root, name)
	}
	if err != nil {
		return nil, err
	}
	v.Data = data2.(map[string]any)
	return v, nil
}

func fromNode(n *yaml.Node, file, path string, prov map[string]Source, order map[string][]string) (any, error) {
	if path != "" && prov != nil {
		prov[path] = Source{File: file, Line: n.Line}
	}
	switch n.Kind {
	case yaml.AliasNode:
		return fromNode(n.Alias, file, path, prov, order)
	case yaml.MappingNode:
		m := map[string]any{}
		explicit := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := n.Content[i], n.Content[i+1]
			if kn.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("%s:%d: map keys must be strings", file, kn.Line)
			}
			if kn.Tag == "!!merge" {
				// YAML merge key: copy keys from the referenced mapping(s)
				// unless set explicitly; earlier sources win.
				srcs := []*yaml.Node{vn}
				if vn.Kind == yaml.SequenceNode {
					srcs = vn.Content
				}
				for _, sn := range srcs {
					mn := sn
					if mn.Kind == yaml.AliasNode {
						mn = mn.Alias
					}
					if mn.Kind != yaml.MappingNode {
						return nil, fmt.Errorf("%s:%d: merge key (<<) value must be a mapping or a list of mappings", file, sn.Line)
					}
					tprov, tord := map[string]Source{}, map[string][]string{}
					sub, err := fromNode(mn, file, path, tprov, tord)
					if err != nil {
						return nil, err
					}
					for _, k := range tord[path] {
						if _, have := m[k]; have || explicit[k] || laterExplicit(n.Content[i+2:], k) {
							continue
						}
						kp := Key(path, k)
						m[k] = sub.(map[string]any)[k]
						order[path] = append(order[path], k)
						CopyOrder(order, tord, kp, kp)
						if prov != nil {
							for pp, src := range tprov {
								if underPath(pp, kp) {
									prov[pp] = src
								}
							}
						}
					}
				}
				continue
			}
			if explicit[kn.Value] {
				return nil, fmt.Errorf("%s:%d: duplicate key %q", file, kn.Line, kn.Value)
			}
			explicit[kn.Value] = true
			if _, merged := m[kn.Value]; merged {
				delete(m, kn.Value)
				order[path] = without(order[path], kn.Value)
			}
			ev, err := fromNode(vn, file, Key(path, kn.Value), prov, order)
			if err != nil {
				return nil, err
			}
			m[kn.Value] = ev
			order[path] = append(order[path], kn.Value)
		}
		return m, nil
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, c := range n.Content {
			ev, err := fromNode(c, file, Index(path, i), prov, order)
			if err != nil {
				return nil, err
			}
			out[i] = ev
		}
		return out, nil
	case yaml.ScalarNode:
		var x any
		if err := n.Decode(&x); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", file, n.Line, err)
		}
		return normalizeScalar(x), nil
	}
	return nil, fmt.Errorf("%s:%d: unsupported YAML node", file, n.Line)
}

func normalizeScalar(x any) any {
	switch n := x.(type) {
	case int:
		return int64(n)
	case uint64:
		if n <= math.MaxInt64 {
			return int64(n)
		}
		return float64(n)
	case float64:
		return n
	}
	return x
}

// FromJSON converts decoded JSON (with json.Number) into a plain tree.
func FromJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return nil, err
	}
	return fixJSON(x), nil
}

func fixJSON(x any) any {
	switch v := x.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	case map[string]any:
		for k, e := range v {
			v[k] = fixJSON(e)
		}
	case []any:
		for i, e := range v {
			v[i] = fixJSON(e)
		}
	}
	return x
}

// ParseJSONOrdered decodes JSON into a plain tree and records map key order
// under path base.
func ParseJSONOrdered(data []byte, base string, order map[string][]string) (any, error) {
	if !json.Valid(data) {
		_, err := FromJSON(data)
		if err == nil {
			err = fmt.Errorf("invalid JSON")
		}
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
		return FromJSON(data)
	}
	return fromNode(doc.Content[0], "", base, nil, order)
}

func laterExplicit(rest []*yaml.Node, k string) bool {
	for i := 0; i+1 < len(rest); i += 2 {
		if rest[i].Tag != "!!merge" && rest[i].Value == k {
			return true
		}
	}
	return false
}

var leadingZero = regexp.MustCompile(`^[-+]?0[0-9_]+$`)

// leadingZeroWarnings flags plain scalars such as 010 or 007. YAML reads
// them as (octal) integers, so 010 becomes 8, while --set keeps them as
// strings (as Helm does). Quoting makes the intent explicit.
func leadingZeroWarnings(n *yaml.Node, file string) []Warning {
	var out []Warning
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Style == 0 && n.Tag == "!!int" && leadingZero.MatchString(n.Value) {
			var x any
			_ = n.Decode(&x)
			out = append(out, Warning{
				Source:  Source{File: file, Line: n.Line},
				Message: fmt.Sprintf("%s is read as the integer %v (YAML octal); quote it (\"%s\") if you mean a string", n.Value, x, n.Value),
			})
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return out
}
