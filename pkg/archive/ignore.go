package archive

import (
	"fmt"
	"regexp"
	"strings"
)

// IgnoreFile is the package-relative file with extra packaging exclusions
// (docs/03 "Layout"), in gitignore syntax.
const IgnoreFile = ".piriignore"

// Ignore is a compiled list of gitignore-style patterns.
type Ignore struct{ rules []ignoreRule }

type ignoreRule struct {
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
	text    string
}

// ParseIgnore compiles gitignore syntax: blank lines and #-comments are
// skipped, ! negates, a trailing / matches directories only, a pattern with
// a / elsewhere is anchored at the package root (a leading / just anchors),
// other patterns match at any depth, and * ? [...] ** have their gitignore
// meanings. As in git, a file inside an excluded directory can't be
// re-included by a negated pattern.
func ParseIgnore(data string) (*Ignore, error) {
	ig := &Ignore{}
	for i, line := range strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n") {
		line = trimTrailingSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{text: line}
		if strings.HasPrefix(line, "!") {
			r.negate, line = true, line[1:]
		} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly, line = true, strings.TrimSuffix(line, "/")
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		expr, err := globRegexp(line)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %v", IgnoreFile, i+1, err)
		}
		if !anchored {
			expr = "(?:.*/)?" + expr
		}
		r.re, err = regexp.Compile("^" + expr + "$")
		if err != nil {
			return nil, fmt.Errorf("%s:%d: bad pattern %q", IgnoreFile, i+1, r.text)
		}
		ig.rules = append(ig.rules, r)
	}
	return ig, nil
}

// trimTrailingSpace drops trailing spaces unless escaped with a backslash.
func trimTrailingSpace(s string) string {
	for strings.HasSuffix(s, " ") && !strings.HasSuffix(s, `\ `) {
		s = s[:len(s)-1]
	}
	return s
}

// globRegexp translates one gitignore pattern (without the leading "/",
// "!" or trailing "/") into a regular expression over a slash path.
func globRegexp(p string) (string, error) {
	var b strings.Builder
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		last := i == len(segs)-1
		if seg == "**" {
			switch {
			case len(segs) == 1:
				b.WriteString(".*")
			case last:
				b.WriteString(".*") // "a/**": everything inside a
			default:
				b.WriteString("(?:.*/)?") // "**/b", "a/**/b": zero or more dirs
			}
			continue
		}
		for j := 0; j < len(seg); j++ {
			c := seg[j]
			switch c {
			case '*':
				b.WriteString("[^/]*")
			case '?':
				b.WriteString("[^/]")
			case '\\':
				if j+1 < len(seg) {
					j++
					b.WriteString(regexp.QuoteMeta(seg[j : j+1]))
				}
			case '[':
				end := strings.IndexByte(seg[j+1:], ']')
				if end < 0 {
					return "", fmt.Errorf("unterminated [ in %q", p)
				}
				class := seg[j+1 : j+1+end]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
				j += end + 1
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		if !last {
			b.WriteString("/")
		}
	}
	return b.String(), nil
}

// match reports the last rule's verdict for one path (true: ignored).
func (ig *Ignore) match(path string, isDir bool) (ignored, decided bool) {
	for _, r := range ig.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(path) {
			ignored, decided = !r.negate, true
		}
	}
	return ignored, decided
}

// Ignored reports whether the package-relative file path is excluded,
// either itself or through one of its parent directories.
func (ig *Ignore) Ignored(path string) bool {
	if ig == nil {
		return false
	}
	parts := strings.Split(path, "/")
	for i := 1; i < len(parts); i++ {
		if ign, _ := ig.match(strings.Join(parts[:i], "/"), true); ign {
			return true
		}
	}
	ign, _ := ig.match(path, false)
	return ign
}
