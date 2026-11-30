package lsp

import (
	"piri.dev/piri/internal/cli"
	"piri.dev/piri/internal/textdiff"
)

// format formats a .star file or piri.yaml as `piri fmt` does. A file that
// doesn't parse is left alone (its syntax error is already a diagnostic).
func (s *Server) format(d *document) []textEdit {
	out, ok, err := cli.Format(d.path, []byte(d.t.src))
	if !ok || err != nil {
		return []textEdit{}
	}
	return d.edits(string(out))
}

// edits returns the line edits that turn the document into text.
func (d *document) edits(text string) []textEdit {
	out := []textEdit{}
	for _, e := range textdiff.Edits(d.t.src, text) {
		out = append(out, textEdit{Range: d.t.rangeOf(d.lineOffset(e.Start), d.lineOffset(e.End)), NewText: e.Text})
	}
	return out
}

// lineOffset is the byte offset of a 0-based line (the end of the text for
// lines past it).
func (d *document) lineOffset(line int) int {
	if line >= len(d.t.lines) {
		return len(d.t.src)
	}
	return d.t.lines[line]
}
