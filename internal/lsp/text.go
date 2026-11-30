package lsp

import (
	"net/url"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// text is a document's content with a line index. It converts between
// LSP positions (UTF-16 or UTF-8 code units), byte offsets and the rune
// columns of Starlark positions.
type text struct {
	src   string
	lines []int // byte offset of each line start
	utf8  bool  // positions count bytes instead of UTF-16 units
}

func newText(src string, utf8Positions bool) *text {
	t := &text{src: src, utf8: utf8Positions, lines: []int{0}}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			t.lines = append(t.lines, i+1)
		}
	}
	return t
}

// line returns line i without its newline.
func (t *text) line(i int) string {
	if i < 0 || i >= len(t.lines) {
		return ""
	}
	end := len(t.src)
	if i+1 < len(t.lines) {
		end = t.lines[i+1] - 1
	}
	return strings.TrimSuffix(t.src[t.lines[i]:end], "\r")
}

// offset converts an LSP position to a byte offset, clamped to the text.
func (t *text) offset(p Position) int {
	if p.Line < 0 {
		return 0
	}
	if p.Line >= len(t.lines) {
		return len(t.src)
	}
	start := t.lines[p.Line]
	l := t.line(p.Line)
	if t.utf8 {
		return start + min(max(p.Character, 0), len(l))
	}
	units := 0
	for i, r := range l {
		if units >= p.Character {
			return start + i
		}
		units += utf16Len(r)
	}
	return start + len(l)
}

// position converts a byte offset to an LSP position.
func (t *text) position(off int) Position {
	off = min(max(off, 0), len(t.src))
	line := sort.Search(len(t.lines), func(i int) bool { return t.lines[i] > off }) - 1
	prefix := t.src[t.lines[line]:off]
	if t.utf8 {
		return Position{Line: line, Character: len(prefix)}
	}
	units := 0
	for _, r := range prefix {
		units += utf16Len(r)
	}
	return Position{Line: line, Character: units}
}

// runeOffset converts a 1-based line and 1-based rune column (Starlark
// positions) to a byte offset.
func (t *text) runeOffset(line, col int) int {
	if line < 1 {
		return 0
	}
	if line > len(t.lines) {
		return len(t.src)
	}
	start := t.lines[line-1]
	l := t.line(line - 1)
	n := 1
	for i := range l {
		if n >= col {
			return start + i
		}
		n++
	}
	return start + len(l)
}

// runePos converts a byte offset to a 1-based line and rune column.
func (t *text) runePos(off int) (line, col int) {
	off = min(max(off, 0), len(t.src))
	l := sort.Search(len(t.lines), func(i int) bool { return t.lines[i] > off }) - 1
	return l + 1, utf8.RuneCountInString(t.src[t.lines[l]:off]) + 1
}

// rangeOf returns the LSP range of src[start:end].
func (t *text) rangeOf(start, end int) Range {
	return Range{Start: t.position(start), End: t.position(end)}
}

func utf16Len(r rune) int {
	if r >= 0x10000 {
		return len(utf16.Encode([]rune{r}))
	}
	return 1
}

// isIdent reports whether c can be part of a Starlark identifier.
func isIdent(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// wordAt returns the identifier around offset: [start, end).
func wordAt(src string, off int) (int, int) {
	start, end := off, off
	for start > 0 && isIdent(src[start-1]) {
		start--
	}
	for end < len(src) && isIdent(src[end]) {
		end++
	}
	return start, end
}

// URIs.

func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" {
		p = strings.TrimPrefix(p, "/")
	}
	return filepath.Clean(filepath.FromSlash(p))
}

func pathToURI(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
