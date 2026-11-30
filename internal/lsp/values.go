package lsp

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/testcase"
	"piri.dev/piri/pkg/values"
)

// valuesFile says which package's values a YAML file holds.
type valuesFile struct {
	m     *model
	scope *scopeInfo
	// base is the path of the values inside the file (spec.values in
	// Release files).
	base []string
	// partial: the file is one layer of several (a Release file's
	// valuesFiles), so missing required values aren't reported.
	partial bool
	// expectError: a test case that expects a render error.
	expectError bool
	// release is the Release file's directory (for spec.valuesFiles).
	release string
}

// classify finds the package whose values file path is, if any:
//   - tests/values/*.yaml of a package (piri test and lint cases);
//   - values*.yaml or *values.yaml inside a package (e.g. from
//     `piri show values`);
//   - Release files (kind: Release): spec.values, for a local spec.package;
//   - files a nearby Release file lists in spec.valuesFiles.
func (s *Server) classify(path, src string) *valuesFile {
	if pkg, ok := releasePackage(src); ok {
		return s.releaseValues(path, pkg, []string{"spec", "values"}, false)
	}
	if root := packageRoot(path); root != "" {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		base := strings.ToLower(filepath.Base(path))
		isValues := strings.HasPrefix(base, "values") || strings.HasSuffix(strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml"), "values")
		inTests := strings.HasPrefix(rel, testcase.Dir+"/") && !strings.Contains(strings.TrimPrefix(rel, testcase.Dir+"/"), "/")
		excluded := strings.HasPrefix(rel, "files/") || strings.HasPrefix(rel, "crds/") || rel == "piri.yaml" || rel == "piri.lock"
		if inTests || isValues && !excluded {
			m := s.modelFor(path)
			if m == nil || m.root == nil {
				return nil
			}
			vf := &valuesFile{m: m, scope: m.root}
			if inTests {
				vf.expectError = strings.Contains(leadingComments(src), "expect-error")
			}
			return vf
		}
		return nil
	}
	// A layer of a Release file in this directory or above it.
	dir := filepath.Dir(path)
	for i := 0; i < 3; i++ {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if e.IsDir() || kindOf(e.Name()) != fileYAML {
				continue
			}
			rf := filepath.Join(dir, e.Name())
			if rf == path {
				continue
			}
			data, ok := s.readFile(rf)
			if !ok {
				continue
			}
			pkg, ok := releasePackage(data)
			if !ok {
				continue
			}
			for _, vf := range releaseValuesFiles(data) {
				if filepath.Join(dir, filepath.FromSlash(vf)) == path {
					return s.releaseValues(rf, pkg, nil, true)
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil
}

func (s *Server) releaseValues(releaseFile, pkg string, base []string, partial bool) *valuesFile {
	if pkg == "" || registry.IsRef(pkg) {
		return nil // registry packages: not resolved by the language server
	}
	dir := pkg
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(releaseFile), filepath.FromSlash(pkg))
	}
	if _, err := os.Stat(filepath.Join(dir, "piri.yaml")); err != nil {
		return nil
	}
	m := s.modelFor(filepath.Join(dir, "piri.yaml"))
	if m == nil || m.root == nil {
		return nil
	}
	return &valuesFile{m: m, scope: m.root, base: base, partial: partial, release: filepath.Dir(releaseFile)}
}

var kindReleaseRe = regexp.MustCompile(`(?m)^kind:\s*["']?Release["']?\s*(#.*)?$`)

// releasePackage returns spec.package of a Release file.
func releasePackage(src string) (string, bool) {
	if !kindReleaseRe.MatchString(src) {
		return "", false
	}
	var r struct {
		Spec struct {
			Package string `yaml:"package"`
		} `yaml:"spec"`
	}
	_ = yaml.Unmarshal([]byte(src), &r)
	return r.Spec.Package, true
}

func releaseValuesFiles(src string) []string {
	var r struct {
		Spec struct {
			ValuesFiles []string `yaml:"valuesFiles"`
		} `yaml:"spec"`
	}
	_ = yaml.Unmarshal([]byte(src), &r)
	return r.Spec.ValuesFiles
}

func leadingComments(src string) string {
	var b strings.Builder
	sc := bufio.NewScanner(strings.NewReader(src))
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "#") {
			break
		}
		b.WriteString(t + "\n")
	}
	return b.String()
}

// YAML structure from text: block-style YAML is located by indentation,
// so it works while the file is being edited and doesn't parse.

// yamlLine is one line of block YAML.
type yamlLine struct {
	indent  int    // spaces before the first "- " or the content
	dashes  int    // "- " item markers before the content
	key     string // the mapping key, if the content is "key: ..."
	keyCol  int    // byte column of the key
	rest    string // after "key:" (trimmed), or the whole content
	isKey   bool
	blank   bool
	keyEnd  int // byte column after the key (and its quotes)
	valCol  int // byte column of the value after the colon
	content string
}

var keyRe = regexp.MustCompile(`^("(?:[^"\\]|\\.)*"|'[^']*'|[^\s#:"'\[\]{},&*!|>%@` + "`" + `-][^:#]*?|-[^\s:#][^:#]*?)\s*:(\s|$)`)

func parseYAMLLine(l string) yamlLine {
	var y yamlLine
	i := 0
	for i < len(l) && l[i] == ' ' {
		i++
	}
	y.indent = i
	for i < len(l) && l[i] == '-' && (i+1 == len(l) || l[i+1] == ' ') {
		y.dashes++
		i++
		for i < len(l) && l[i] == ' ' {
			i++
		}
	}
	y.content = l[i:]
	t := strings.TrimSpace(y.content)
	if t == "" || strings.HasPrefix(t, "#") {
		y.blank = y.dashes == 0
		return y
	}
	if m := keyRe.FindStringSubmatchIndex(y.content); m != nil {
		raw := y.content[m[2]:m[3]]
		y.isKey = true
		y.key = unquoteKey(raw)
		y.keyCol = i
		y.keyEnd = i + len(raw)
		colon := strings.IndexByte(y.content[m[3]:], ':') + m[3]
		y.valCol = i + colon + 1
		for y.valCol < len(l) && l[y.valCol] == ' ' {
			y.valCol++
		}
		y.rest = strings.TrimSpace(stripComment(y.content[colon+1:]))
	} else {
		y.rest = t
	}
	return y
}

func unquoteKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, `"`) {
		if s, err := strconv.Unquote(raw); err == nil {
			return s
		}
	}
	if strings.HasPrefix(raw, "'") && strings.HasSuffix(raw, "'") && len(raw) >= 2 {
		return strings.ReplaceAll(raw[1:len(raw)-1], "''", "'")
	}
	return raw
}

func stripComment(s string) string {
	if i := strings.Index(s, " #"); i >= 0 {
		return s[:i]
	}
	if strings.HasPrefix(strings.TrimSpace(s), "#") {
		return ""
	}
	return s
}

// opens reports whether a key line opens a nested block (no inline value).
func (y yamlLine) opens() bool {
	return y.isKey && (y.rest == "" || strings.HasPrefix(y.rest, "&"))
}

// yamlPath returns the path of the parents of a position on line idx
// whose content starts at column col (dashes: the "- " markers before it
// on that line, at column indent).
func yamlPath(lines []string, idx, indent, dashes, col int) []string {
	var rev []string
	target, allowEq := col, false
	if dashes > 0 {
		for range dashes {
			rev = append(rev, "[]")
		}
		target, allowEq = indent, true
	}
	for i := idx - 1; i >= 0 && target > 0 || i >= 0 && allowEq; i-- {
		y := parseYAMLLine(lines[i])
		if y.blank || y.dashes == 0 && !y.isKey && strings.TrimSpace(y.content) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "#") {
			continue
		}
		eff := y.indent + 2*y.dashes
		parentKey := y.opens() && (eff < target || allowEq && eff <= target)
		switch {
		case y.dashes > 0 && parentKey:
			rev = append(rev, y.key)
			for range y.dashes {
				rev = append(rev, "[]")
			}
			target, allowEq = y.indent, true
		case y.dashes > 0 && y.indent < target:
			for range y.dashes {
				rev = append(rev, "[]")
			}
			target, allowEq = y.indent, true
		case y.dashes == 0 && parentKey:
			rev = append(rev, y.key)
			target, allowEq = y.indent, false
		case y.dashes == 0 && y.indent < target:
			return reverse(rev) // a scalar at a lower indent: malformed
		}
		if target == 0 && !allowEq {
			break
		}
	}
	return reverse(rev)
}

func reverse(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[len(xs)-1-i] = x
	}
	return out
}

// siblingKeys lists the keys of the mapping a key at column col of line
// idx belongs to.
func siblingKeys(lines []string, idx, col int) map[string]bool {
	keys := map[string]bool{}
	scan := func(from, step int) {
		for i := from; i >= 0 && i < len(lines); i += step {
			y := parseYAMLLine(lines[i])
			if y.blank {
				continue
			}
			eff := y.indent + 2*y.dashes
			switch {
			case y.isKey && eff == col:
				keys[y.key] = true
				if y.dashes > 0 && step < 0 {
					return // the first key of this list item
				}
			case eff < col, y.dashes > 0 && y.indent < col:
				if step > 0 && y.dashes > 0 && y.indent+2*y.dashes == col && y.isKey {
					return
				}
				return
			}
		}
	}
	scan(idx-1, -1)
	scan(idx+1, 1)
	return keys
}

// valuesAt resolves the type of the values at a YAML path, if the path
// is inside the file's values.
func (a *analysis) valuesAt(vf *valuesFile, path []string) (typ, bool) {
	if len(path) < len(vf.base) {
		return nil, false
	}
	for i, seg := range vf.base {
		if path[i] != seg {
			return nil, false
		}
	}
	if vf.scope == nil || vf.scope.schema == nil {
		return nil, true
	}
	var t typ = &valT{s: vf.scope.schema, scope: vf.scope}
	for _, seg := range path[len(vf.base):] {
		if seg == "[]" {
			t = a.elem(t)
		} else {
			t, _ = a.keyType(t, seg)
		}
		if t == nil {
			return nil, true
		}
	}
	return t, true
}

// Completion.

func (s *Server) completeValues(d *document, off int) []completionItem {
	vf := s.classify(d.path, d.t.src)
	if vf == nil {
		return nil
	}
	a := s.newAnalysis(vf.m)
	pos := d.t.position(off)
	lines := strings.Split(d.t.src, "\n")
	if pos.Line >= len(lines) {
		return nil
	}
	lineStart := d.t.lines[pos.Line]
	prefix := d.t.src[lineStart:off]
	y := parseYAMLLine(prefix)
	full := parseYAMLLine(strings.TrimRight(lines[pos.Line], "\r"))
	if strings.HasPrefix(strings.TrimSpace(prefix), "#") {
		return nil
	}
	col := y.indent + 2*y.dashes
	if y.isKey && off-lineStart >= y.valCol-1 && strings.Contains(prefix[y.keyCol:], ":") {
		// A value: "key: <cursor>".
		parents := yamlPath(lines, pos.Line, y.indent, y.dashes, col)
		t, ok := a.valuesAt(vf, append(parents, y.key))
		if !ok {
			return nil
		}
		start := lineStart + y.valCol
		if start > off {
			start = off
		}
		end := lineStart + len(strings.TrimRight(lines[pos.Line], "\r"))
		return scalarItems(t, d.t.rangeOf(start, end))
	}
	if y.isKey {
		return nil
	}
	// A key: the content typed so far is the key's prefix.
	parents := yamlPath(lines, pos.Line, y.indent, y.dashes, col)
	t, ok := a.valuesAt(vf, parents)
	if !ok {
		return nil
	}
	if y.dashes > 0 && strings.TrimSpace(y.content) == "" {
		// "- <cursor>": an item of a list of scalars, or the first key of
		// an object item.
		if items := scalarItems(t, d.t.rangeOf(off, off)); len(items) > 0 {
			return items
		}
	}
	start := lineStart + col
	end := lineStart + len(strings.TrimRight(lines[pos.Line], "\r"))
	if full.isKey {
		end = lineStart + full.keyEnd
	}
	used := siblingKeys(lines, pos.Line, col)
	var out []completionItem
	for _, it := range a.keys(a.indexable(t)) {
		if used[it.name] {
			continue
		}
		text := yamlKey(it.name) + ": "
		if full.isKey {
			text = yamlKey(it.name)
		}
		out = append(out, toCompletion(it, d.t.rangeOf(start, end), text))
	}
	return out
}

func yamlKey(k string) string {
	if regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-/]*$`).MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}

// scalarItems completes the values of enums and booleans.
func scalarItems(t typ, r Range) []completionItem {
	var vals []string
	switch t := t.(type) {
	case *valT:
		switch t.s.Kind {
		case schema.Enum:
			for _, v := range t.s.EnumValues {
				vals = append(vals, yamlScalar(v))
			}
		case schema.Bool:
			vals = []string{"true", "false"}
		}
	case *k8sT:
		for _, v := range enumValues(t) {
			vals = append(vals, yamlScalar(v))
		}
		if t.f.Kind == types.KindBoolean {
			vals = []string{"true", "false"}
		}
	}
	var out []completionItem
	for _, v := range vals {
		out = append(out, toCompletion(item{name: v, kind: kindValue}, r, ""))
	}
	return out
}

func yamlScalar(v any) string {
	s, ok := v.(string)
	if !ok {
		return scalarString(v)
	}
	b, err := yaml.Marshal(s)
	if err != nil {
		return strconv.Quote(s)
	}
	return strings.TrimSpace(string(b))
}

// Hover and definition.

// keyAt returns the YAML path of the key under the cursor.
func keyAt(d *document, off int) ([]string, int, int, bool) {
	pos := d.t.position(off)
	lines := strings.Split(d.t.src, "\n")
	if pos.Line >= len(lines) {
		return nil, 0, 0, false
	}
	l := strings.TrimRight(lines[pos.Line], "\r")
	y := parseYAMLLine(l)
	c := off - d.t.lines[pos.Line]
	if !y.isKey || c < y.keyCol || c > y.keyEnd {
		return nil, 0, 0, false
	}
	parents := yamlPath(lines, pos.Line, y.indent, y.dashes, y.indent+2*y.dashes)
	start := d.t.lines[pos.Line] + y.keyCol
	return append(parents, y.key), start, d.t.lines[pos.Line] + y.keyEnd, true
}

func (s *Server) hoverValues(d *document, off int) *hover {
	path, start, end, ok := keyAt(d, off)
	if !ok {
		return nil
	}
	vf := s.classify(d.path, d.t.src)
	if vf == nil {
		return nil
	}
	a := s.newAnalysis(vf.m)
	parent, ok := a.valuesAt(vf, path[:len(path)-1])
	if !ok {
		return nil
	}
	_, it := a.keyType(a.indexable(parent), path[len(path)-1])
	if it.name == "" {
		return nil
	}
	r := d.t.rangeOf(start, end)
	md := itemHover(it, "value") + s.typeLink(a, it.t)
	return &hover{Contents: markupContent{Kind: "markdown", Value: md}, Range: &r}
}

func (s *Server) definitionValues(d *document, off int) []Location {
	path, _, _, ok := keyAt(d, off)
	if !ok {
		return nil
	}
	vf := s.classify(d.path, d.t.src)
	if vf == nil {
		return nil
	}
	if len(path) == 2 && path[0] == "spec" && path[1] == "package" && vf.release != "" {
		return []Location{{URI: pathToURI(filepath.Join(vf.m.dir, "piri.yaml"))}}
	}
	a := s.newAnalysis(vf.m)
	t, ok := a.valuesAt(vf, path)
	if !ok {
		return nil
	}
	if v, ok := t.(*valT); ok {
		if tg := a.schemaTarget(v.scope, v.path); tg != nil {
			return s.locations(tg)
		}
	}
	// Inside an s.k8s value: the Kubernetes field, else the values field
	// that holds it.
	if parent, ok := a.valuesAt(vf, path[:len(path)-1]); ok {
		if tg := a.fieldTarget(a.indexable(parent), path[len(path)-1]); tg != nil {
			return s.locations(tg)
		}
	}
	// Else the values field that holds it.
	for i := len(path) - 1; i > len(vf.base); i-- {
		if v, ok := mustValues(a.valuesAt(vf, path[:i])); ok {
			if tg := a.schemaTarget(v.scope, v.path); tg != nil {
				return s.locations(tg)
			}
		}
	}
	return nil
}

func mustValues(t typ, ok bool) (*valT, bool) {
	v, isVal := t.(*valT)
	return v, ok && isVal
}

// Diagnostics.

// checkValues validates a values file against its package's schema.
func (s *Server) checkValues(d *document) []diagnostic {
	vf := s.classify(d.path, d.t.src)
	if vf == nil {
		return nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(d.t.src), &root); err != nil {
		return []diagnostic{yamlErrorDiag(d, err)}
	}
	if len(root.Content) == 0 || vf.expectError || vf.scope == nil || vf.scope.schema == nil {
		return nil
	}
	node := root.Content[0]
	for _, seg := range vf.base {
		node = mapValue(node, seg)
		if node == nil {
			return nil
		}
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return nil
	}
	vals, err := values.Parse(d.name(), data)
	if err != nil {
		return []diagnostic{{Range: d.t.rangeOf(0, 0), Severity: severityError, Source: "piri", Message: err.Error()}}
	}
	res := schema.Apply(vf.scope.schema, vals)
	var out []diagnostic
	add := func(p schema.Problem, sev int) {
		if vf.partial && p.Message == "required value is missing" {
			return
		}
		msg := p.Message
		if rest, ok := strings.CutPrefix(msg, "unknown key"); ok {
			msg = "unknown key " + strconv.Quote(values.DisplayPath(p.Path)) + rest
		} else {
			msg = values.DisplayPath(p.Path) + ": " + msg
		}
		r := locate(d, node, splitValuesPath(p.Path))
		out = append(out, diagnostic{Range: r, Severity: sev, Source: "piri", Message: msg})
	}
	for _, p := range res.Errors {
		add(p, severityError)
	}
	for _, p := range res.Warnings {
		add(p, severityWarning)
	}
	return out
}

func yamlErrorDiag(d *document, err error) diagnostic {
	msg := err.Error()
	line := 0
	if m := regexp.MustCompile(`line (\d+):`).FindStringSubmatch(msg); m != nil {
		line, _ = strconv.Atoi(m[1])
		line--
	}
	off := 0
	if line >= 0 && line < len(d.t.lines) {
		off = d.t.lines[line]
	}
	return diagnostic{Range: d.t.rangeOf(off, off+len(d.t.line(line))), Severity: severityError, Source: "piri", Message: strings.TrimPrefix(msg, "yaml: ")}
}

func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// splitValuesPath splits ".a.b[0][\"c.d\"]" into ["a", "b", "0", "c.d"].
func splitValuesPath(p string) []string {
	var out []string
	for len(p) > 0 {
		switch p[0] {
		case '.':
			p = p[1:]
			i := strings.IndexAny(p, ".[")
			if i < 0 {
				i = len(p)
			}
			out = append(out, p[:i])
			p = p[i:]
		case '[':
			end := strings.Index(p, "]")
			if strings.HasPrefix(p, `["`) {
				// Quoted key; find the closing quote.
				q, err := strconv.QuotedPrefix(p[1:])
				if err != nil {
					return out
				}
				k, _ := strconv.Unquote(q)
				out = append(out, k)
				p = p[1+len(q):]
				p = strings.TrimPrefix(p, "]")
				continue
			}
			if end < 0 {
				return out
			}
			out = append(out, p[1:end])
			p = p[end+1:]
		default:
			return out
		}
	}
	return out
}

// locate finds the key (or item) of a path in a YAML tree; it falls back
// to the deepest node found.
func locate(d *document, n *yaml.Node, path []string) Range {
	best := n
	var bestKey *yaml.Node
	for _, seg := range path {
		switch n.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == seg {
					bestKey, next = n.Content[i], n.Content[i+1]
				}
			}
			if next == nil {
				goto done
			}
			n = next
		case yaml.SequenceNode:
			i, err := strconv.Atoi(seg)
			if err != nil || i >= len(n.Content) {
				goto done
			}
			n = n.Content[i]
			bestKey = n
		default:
			goto done
		}
		best = n
	}
done:
	target := best
	if bestKey != nil {
		target = bestKey
	}
	if target.Line == 0 {
		return d.t.rangeOf(0, 0)
	}
	line := target.Line - 1
	if line >= len(d.t.lines) {
		return d.t.rangeOf(0, 0)
	}
	l := d.t.line(line)
	start := d.t.lines[line] + min(max(target.Column-1, 0), len(l))
	end := d.t.lines[line] + len(l)
	if target.Kind == yaml.ScalarNode && target == bestKey {
		end = min(start+len(target.Value), d.t.lines[line]+len(l))
		if end == start {
			end = d.t.lines[line] + len(l)
		}
	}
	return d.t.rangeOf(start, end)
}

// docLine returns the 0-based line where YAML document index starts in
// file. A leading "---" doesn't start a second document.
func docLine(file string, index int) int {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0
	}
	starts := []int{0}
	content := false
	for i, l := range strings.Split(string(data), "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "---"):
			if content {
				starts = append(starts, i+1)
			} else {
				starts[len(starts)-1] = i + 1
			}
			content = false
		case t != "" && !strings.HasPrefix(t, "#"):
			content = true
		}
	}
	if index < len(starts) {
		return starts[index]
	}
	return 0
}
