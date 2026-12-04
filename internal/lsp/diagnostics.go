package lsp

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	st "go.starlark.net/types"

	"piri.dev/piri/internal/cli"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
)

// Diagnostics come from two places:
//   - live checks of open documents on every change: Starlark syntax and
//     undefined names, values files against their schema;
//   - `piri lint` of the package on open and on save, in the background.
//
// A document's published diagnostics are the union of both.

type diagStore struct {
	s       *Server
	mu      sync.Mutex
	live    map[string][]diagnostic          // by URI
	liveVal map[string]bool                  // URIs whose values are checked live
	liveTyp map[string]bool                  // URIs whose types are checked live
	lints   map[string]map[string][]lintDiag // by package root, then URI
	running map[string]bool                  // lint running, by root
	pending map[string]bool                  // lint requested while running
	labels  map[string]map[string]string     // by root: dependency label -> dir
	sent    map[string]bool                  // URIs with published diagnostics
	wg      sync.WaitGroup
}

type lintDiag struct {
	diagnostic
	values bool // a values finding (checked live when the file is open)
	static bool // a static (types) error (checked live when the file is open)
}

func newDiagStore(s *Server) *diagStore {
	return &diagStore{
		s:       s,
		live:    map[string][]diagnostic{},
		liveVal: map[string]bool{},
		liveTyp: map[string]bool{},
		lints:   map[string]map[string][]lintDiag{},
		running: map[string]bool{},
		pending: map[string]bool{},
		labels:  map[string]map[string]string{},
		sent:    map[string]bool{},
	}
}

func (ds *diagStore) setLive(uri string, d []diagnostic) {
	ds.mu.Lock()
	if d == nil {
		delete(ds.live, uri)
	} else {
		ds.live[uri] = d
	}
	ds.mu.Unlock()
	ds.publish(uri)
}

func (ds *diagStore) linted(root string) bool {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	_, ok := ds.lints[root]
	return ok || ds.running[root]
}

// lint runs `piri lint` for the package at root.
func (ds *diagStore) lint(root string) {
	if ds.s.lintOff {
		return
	}
	labels := map[string]string{}
	if m := ds.s.modelFor(filepath.Join(root, "piri.yaml")); m != nil {
		m.walk(func(sc *scopeInfo) { labels[sc.label] = sc.dir })
	}
	ds.mu.Lock()
	ds.labels[root] = labels
	if ds.running[root] {
		ds.pending[root] = true
		ds.mu.Unlock()
		return
	}
	ds.running[root] = true
	ds.mu.Unlock()
	ds.wg.Add(1)
	run := func() {
		defer ds.wg.Done()
		for {
			found := lintFindings(root, labels, ds.s.utf8)
			ds.mu.Lock()
			old := ds.lints[root]
			ds.lints[root] = found
			again := ds.pending[root]
			ds.pending[root] = false
			labels = ds.labels[root]
			if !again {
				ds.running[root] = false
			}
			ds.mu.Unlock()
			uris := map[string]bool{}
			for u := range old {
				uris[u] = true
			}
			for u := range found {
				uris[u] = true
			}
			for u := range uris {
				ds.publish(u)
			}
			if !again {
				return
			}
		}
	}
	if ds.s.lintSync {
		run()
	} else {
		go run()
	}
}

func (ds *diagStore) publish(uri string) {
	ds.mu.Lock()
	var out []diagnostic
	seen := map[string]bool{}
	add := func(d diagnostic) {
		key := strconv.Itoa(d.Range.Start.Line) + ":" + d.Message
		if !seen[key] {
			seen[key] = true
			out = append(out, d)
		}
	}
	for _, d := range ds.live[uri] {
		add(d)
	}
	for _, byURI := range ds.lints {
		for _, d := range byURI[uri] {
			if d.values && ds.liveVal[uri] || d.static && ds.liveTyp[uri] {
				continue
			}
			add(d.diagnostic)
		}
	}
	if len(out) == 0 && !ds.sent[uri] {
		ds.mu.Unlock()
		return
	}
	ds.sent[uri] = len(out) > 0
	ds.mu.Unlock()
	if out == nil {
		out = []diagnostic{}
	}
	ds.s.conn.notify("textDocument/publishDiagnostics", publishDiagnosticsParams{URI: uri, Diagnostics: out})
}

// checkLive runs the live checks of an open document.
func (s *Server) checkLive(d *document) {
	if _, _, ok := stubFile(d.path); ok {
		return // generated for reading: its bodies are only docstrings
	}
	switch kindOf(d.path) {
	case fileStar:
		diags, typed := s.checkStar(d)
		s.diags.mu.Lock()
		s.diags.liveTyp[d.uri] = typed
		s.diags.mu.Unlock()
		s.diags.setLive(d.uri, diags)
	case fileYAML:
		vd := s.checkValues(d)
		s.diags.mu.Lock()
		s.diags.liveVal[d.uri] = s.classify(d.path, d.t.src) != nil
		s.diags.mu.Unlock()
		s.diags.setLive(d.uri, vd)
	}
}

// checkStar reports the static errors of a Starlark file: syntax errors,
// undefined names and type errors, as piri reports them before running
// it. It reports true if the file's types were checked (it belongs to a
// package whose modules load).
func (s *Server) checkStar(d *document) ([]diagnostic, bool) {
	f, err := eval.FileOptions.Parse(d.name(), d.t.src, 0)
	if err != nil {
		var se syntax.Error
		if errors.As(err, &se) {
			return []diagnostic{s.starDiag(d, se.Pos, 0, se.Msg)}, false
		}
		return []diagnostic{{Range: d.t.rangeOf(0, 0), Severity: severityError, Source: "piri", Message: err.Error()}}, false
	}
	a := s.newAnalysis(s.modelFor(d.path))
	if sf := a.file(d.path); sf != nil {
		if an := a.checked(sf); an != nil && an.LoadErr == nil {
			var out []diagnostic
			for _, e := range an.Errors {
				out = append(out, s.diagAt(d, e))
			}
			return out, true
		}
	}
	// Outside a package (or when a load fails): names only.
	isPredeclared := func(name string) bool { return a.isPredeclared(nil, name) || name == "__piri_at" }
	isUniversal := func(name string) bool { return starlark.Universe.Has(name) || st.Universe[name] != nil }
	var out []diagnostic
	var el resolve.ErrorList
	if errors.As(resolve.File(f, isPredeclared, isUniversal), &el) {
		for _, e := range el {
			out = append(out, s.starDiag(d, e.Pos, 0, e.Msg))
		}
	}
	return out, false
}

// diagAt converts a diagnostic of the document's file.
func (s *Server) diagAt(d *document, e *diag.Diagnostic) diagnostic {
	msg := e.Message
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	if e.Location.Line == 0 {
		return diagnostic{Range: d.t.rangeOf(0, 0), Severity: severityError, Source: "piri", Message: msg}
	}
	p := syntax.Position{Line: int32(e.Location.Line), Col: int32(e.Location.Col)}
	dg := s.starDiag(d, p, 0, msg)
	if e.Location.Span > 1 {
		off := d.t.runeOffset(e.Location.Line, e.Location.Col)
		dg.Range = d.t.rangeOf(off, min(off+e.Location.Span, len(d.t.src)))
	}
	return dg
}

// starDiag makes a diagnostic at a Starlark position, underlining the
// identifier there.
func (s *Server) starDiag(d *document, p syntax.Position, sev int, msg string) diagnostic {
	if sev == 0 {
		sev = severityError
	}
	off := d.t.runeOffset(int(p.Line), int(p.Col))
	_, end := wordAt(d.t.src, off)
	if end == off {
		end = off + 1
		if end > len(d.t.src) || d.t.src[off] == '\n' {
			end = off
		}
	}
	return diagnostic{Range: d.t.rangeOf(off, end), Severity: sev, Source: "piri", Message: msg}
}

var originRe = regexp.MustCompile(`^(.*):(\d+)$`)

// lintFindings runs lint and maps its findings to documents.
func lintFindings(root string, labels map[string]string, utf8 bool) map[string][]lintDiag {
	out := map[string][]lintDiag{}
	texts := map[string]*text{}
	textOf := func(p string) *text {
		if t, ok := texts[p]; ok {
			return t
		}
		data, err := os.ReadFile(p)
		var t *text
		if err == nil {
			t = newText(string(data), utf8)
		}
		texts[p] = t
		return t
	}
	for _, f := range cli.Lint(root) {
		file, line, col, span := "", 0, 0, 0
		d := f.Diagnostic
		loc := d.Location
		if loc.IsZero() || strings.HasPrefix(loc.File, "@") || loc.File == "<builtin>" {
			// In @std or a built-in: point at the first frame in a package.
			for _, fr := range d.Stack {
				if !fr.Location.IsZero() && !strings.HasPrefix(fr.Location.File, "@") {
					loc = fr.Location
					break
				}
			}
		}
		switch {
		case !loc.IsZero() && !strings.HasPrefix(loc.File, "@"):
			dir := root
			if loc.Package != "" {
				dir = labels[loc.Package]
			}
			if dir != "" {
				file, line, col, span = filepath.Join(dir, filepath.FromSlash(loc.File)), loc.Line, loc.Col, loc.Span
			}
		case d.Origin != "":
			if m := originRe.FindStringSubmatch(d.Origin); m != nil {
				file = m[1]
				if !filepath.IsAbs(file) {
					file = filepath.Join(root, file)
				}
				line, _ = strconv.Atoi(m[2])
			}
		case f.File != "":
			file = filepath.Join(root, filepath.FromSlash(f.File))
		}
		if file == "" {
			file = filepath.Join(root, "piri.yaml")
		}
		r := Range{}
		if line > 0 {
			if t := textOf(file); t != nil {
				// Diagnostic columns count runes.
				l := t.line(line - 1)
				startOff := t.runeOffset(line, max(col, 1))
				endOff := t.lines[line-1] + len(l)
				if col > 0 {
					endOff = t.runeOffset(line, col+max(span, 1))
					if span == 0 {
						_, endOff = wordAt(t.src, startOff)
						if endOff == startOff {
							endOff = min(startOff+1, t.lines[line-1]+len(l))
						}
					}
				}
				r = t.rangeOf(startOff, endOff)
			} else {
				r = Range{Start: Position{Line: line - 1}, End: Position{Line: line - 1}}
			}
		}
		sev := severityError
		if d.Severity == diag.Warning {
			sev = severityWarning
		}
		uri := pathToURI(file)
		out[uri] = append(out[uri], lintDiag{
			diagnostic: diagnostic{Range: r, Severity: sev, Source: "piri lint", Message: lintMessage(d, loc)},
			values:     d.Stage == "values" && kindOf(file) == fileYAML,
			static:     d.Stage == "types",
		})
	}
	return out
}

func lintMessage(d *diag.Diagnostic, used diag.Location) string {
	msg := d.Message
	if d.Origin != "" && !originRe.MatchString(d.Origin) {
		msg += " (from " + d.Origin + ")"
	}
	if d.Location != used && !d.Location.IsZero() {
		msg += "\nat " + d.Location.String()
	}
	if d.Hint != "" {
		msg += "\nhint: " + d.Hint
	}
	for _, n := range d.Notes {
		msg += "\nnote: " + n
	}
	return msg
}
