package lsp

import (
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/eval"
)

// cursorMark is inserted at the cursor before parsing, so the node being
// completed exists in the syntax tree even when it is still empty.
const cursorMark = "__piri__"

// scanState describes the end of a Starlark source prefix.
type scanState struct {
	inString     bool
	quote        string // `"`, `'`, `"""` or `'''`
	contentStart int    // offset after the opening quote
	strPrev      string // the significant token before the string
	stack        []byte // open brackets
	prev         string // the last significant token ("{", ",", "id", "str", ...)
	logical      int    // offset where the current logical line starts
}

// scan tokenizes src just enough to know whether its end is inside a
// string or comment, which brackets are open and what came last.
func scan(src string) scanState {
	var st scanState
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '\n':
			i++
			if len(st.stack) == 0 && !strings.HasSuffix(strings.TrimRight(src[:i-1], " \t\r"), "\\") {
				st.logical = i
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\\':
			i++
		case c == '"' || c == '\'' || (strings.ContainsRune("rRbB", rune(c)) && stringStart(src[i:])):
			start := i
			raw := false
			for i < len(src) && src[i] != '"' && src[i] != '\'' {
				if src[i] == 'r' || src[i] == 'R' {
					raw = true
				}
				i++
			}
			q := src[i : i+1]
			if strings.HasPrefix(src[i:], q+q+q) {
				q = q + q + q
			}
			i += len(q)
			content := i
			closed := false
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if len(q) == 1 && src[i] == '\n' {
					break // unterminated single-quoted string
				}
				if strings.HasPrefix(src[i:], q) {
					i += len(q)
					closed = true
					break
				}
				i++
			}
			_ = raw
			if !closed && i >= len(src) {
				st.inString, st.quote, st.contentStart, st.strPrev = true, q, content, st.prev
				_ = start
				return st
			}
			st.prev = "str"
		case isIdent(c):
			j := i
			for j < len(src) && isIdent(src[j]) {
				j++
			}
			st.prev = "id"
			if w := src[i:j]; isKeyword(w) {
				st.prev = w
			}
			i = j
		case c == '(' || c == '[' || c == '{':
			st.stack = append(st.stack, c)
			st.prev = string(c)
			i++
		case c == ')' || c == ']' || c == '}':
			if len(st.stack) > 0 {
				st.stack = st.stack[:len(st.stack)-1]
			}
			st.prev = string(c)
			i++
		default:
			j := i + 1
			if j < len(src) && strings.ContainsRune("=<>!*/+-%&|^", rune(src[j])) && strings.ContainsRune("=<>!*/+-%&|^", rune(c)) {
				j++
			}
			st.prev = src[i:j]
			i = j
		}
	}
	return st
}

// stringStart reports whether s starts with a string prefix (r, b, rb) and a quote.
func stringStart(s string) bool {
	for i := 0; i < len(s) && i < 3; i++ {
		switch s[i] {
		case '"', '\'':
			return i > 0
		case 'r', 'R', 'b', 'B':
		default:
			return false
		}
	}
	return false
}

func isKeyword(w string) bool {
	switch w {
	case "and", "break", "continue", "def", "elif", "else", "for", "if", "in", "lambda", "load", "not", "or", "pass", "return", "while":
		return true
	}
	return false
}

var closer = map[byte]byte{'(': ')', '[': ']', '{': '}'}

// parsed is a document parsed for one request, possibly repaired.
type parsed struct {
	src string
	ast *syntax.File
}

// parseAt parses src for a request at offset off. With mark, the cursor
// mark is inserted at off. If src doesn't parse, it is repaired: the
// current statement is cut at the cursor and its brackets and string are
// closed. Line numbers are preserved.
func parseAt(name, src string, off int, mark bool) parsed {
	st := scan(src[:off])
	ins := ""
	if mark {
		ins = cursorMark
	}
	dictKey := func(prev string) bool {
		return len(st.stack) > 0 && st.stack[len(st.stack)-1] == '{' && (prev == "{" || prev == ",")
	}
	var cands []string
	if mark && !st.inString && dictKey(st.prev) {
		cands = append(cands, src[:off]+ins+": 0"+src[off:])
	}
	if mark && st.inString && dictKey(st.strPrev) {
		// {"key‸"}: make it a key, keeping the rest of the file.
		if i := strings.Index(src[off:], st.quote); i >= 0 && !strings.Contains(src[off:off+i], "\n") {
			q := off + i + len(st.quote)
			cands = append(cands, src[:off]+ins+src[off:q]+": 0"+src[q:])
		}
	}
	if !mark {
		cands = append(cands, src)
	} else {
		cands = append(cands, src[:off]+ins+src[off:])
	}

	// Repairs: cut the line at the cursor and close what is open.
	end := off
	if !mark {
		_, end = wordAt(src, off)
		if st.inString {
			if i := strings.Index(src[off:], st.quote); i >= 0 && !strings.Contains(src[off:off+i], "\n") {
				end = off + i
			}
		}
		st = scan(src[:end])
	}
	fix := src[:end] + ins
	if st.inString {
		fix += st.quote
		logical := strings.TrimSpace(src[st.logical:end])
		switch {
		case strings.HasPrefix(logical, "load") && len(st.stack) == 1 && st.strPrev == "(":
			fix += `, "_"` // load() needs a symbol
		case dictKey(st.strPrev):
			fix += ": 0"
		}
	} else if mark && dictKey(st.prev) {
		fix += ": 0"
	}
	for i := len(st.stack) - 1; i >= 0; i-- {
		fix += string(closer[st.stack[i]])
	}
	if needsBody(src[st.logical:end]) {
		fix += ": pass"
	}
	lineEnd := strings.IndexByte(src[end:], '\n')
	rest := ""
	if lineEnd >= 0 {
		rest = src[end+lineEnd:]
	}
	cands = append(cands, fix+keepTopLevel(rest), fix+blankLines(rest))
	for _, c := range cands {
		if f, err := eval.FileOptions.Parse(name, c, 0); err == nil {
			return parsed{src: c, ast: f}
		}
	}
	return parsed{src: cands[0]}
}

// needsBody reports whether a logical line is a compound statement header
// without its colon (e.g. "if v.ingress.").
func needsBody(logical string) bool {
	l := strings.TrimSpace(logical)
	word := l
	if i := strings.IndexFunc(l, func(r rune) bool { return !isIdent(byte(r)) || r > 0x7f }); i >= 0 {
		word = l[:i]
	}
	switch word {
	case "if", "elif", "for", "while", "def":
	default:
		return false
	}
	depth := 0
	for _, c := range l {
		switch c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ':':
			if depth == 0 {
				return false
			}
		}
	}
	return true
}

// keepTopLevel blanks the lines of rest (which starts with a newline) up
// to the next top-level statement, keeping line numbers.
func keepTopLevel(rest string) string {
	lines := strings.Split(rest, "\n")
	for i := 1; i < len(lines); i++ {
		l := lines[i]
		if l == "" || l[0] == ' ' || l[0] == '\t' || l[0] == '#' || strings.ContainsRune(")]}", rune(l[0])) || l[0] == '\r' {
			lines[i] = ""
			continue
		}
		break
	}
	return strings.Join(lines, "\n")
}

func blankLines(rest string) string {
	return strings.Repeat("\n", strings.Count(rest, "\n"))
}

// markNode finds the identifier or string literal holding the cursor mark
// and the nodes enclosing it, outermost first.
func markNode(f *syntax.File) []syntax.Node {
	var target syntax.Node
	syntax.Walk(f, func(n syntax.Node) bool {
		if n == nil || target != nil {
			return false
		}
		switch n := n.(type) {
		case *syntax.Ident:
			if strings.Contains(n.Name, cursorMark) {
				target = n
			}
		case *syntax.Literal:
			if s, ok := n.Value.(string); ok && strings.Contains(s, cursorMark) {
				target = n
			}
		}
		return true
	})
	if target == nil {
		return nil
	}
	start, _ := target.Span()
	chain := enclosing(f, start)
	for i, n := range chain {
		if n == target {
			return chain[:i+1]
		}
	}
	// load("m", "x"): the From ident sits inside the string literal's span.
	return append(chain, target)
}
