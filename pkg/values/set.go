package values

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// SetKind selects how a --set* flag value is interpreted.
type SetKind int

const (
	SetInfer  SetKind = iota // --set: true/false/null/integers inferred
	SetString                // --set-string
	SetJSON                  // --set-json
	SetFile                  // --set-file: value is a path whose contents become a string
)

func (k SetKind) flag() string {
	return [...]string{"--set", "--set-string", "--set-json", "--set-file"}[k]
}

type segment struct {
	key   string
	index int
	isIdx bool
}

var intRe = regexp.MustCompile(`^[-+]?(0|[1-9][0-9]*)$`)

// ParseSet parses one --set style argument, which may hold several
// comma-separated assignments (a=1,b.c=2), into a Values layer.
// Use `\.`, `\,` and `\=` to escape separators in keys and values.
func ParseSet(kind SetKind, arg string) (*Values, error) {
	v := New()
	var assigns []string
	if kind == SetJSON {
		assigns = []string{arg} // JSON values contain commas
	} else {
		assigns = splitUnescaped(arg, ',')
	}
	for _, a := range assigns {
		parts := splitUnescapedN(a, '=', 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("%s %q: expected key=value", kind.flag(), a)
		}
		segs, err := parsePath(parts[0])
		if err != nil {
			return nil, fmt.Errorf("%s %q: %w", kind.flag(), a, err)
		}
		raw := unescape(parts[1])
		var val any
		switch kind {
		case SetInfer:
			val = infer(raw)
		case SetString:
			val = raw
		case SetJSON:
			val, err = ParseJSONOrdered([]byte(parts[1]), segPath(segs), v.Order)
			if err != nil {
				return nil, fmt.Errorf("--set-json %q: %w", a, err)
			}
		case SetFile:
			b, err := os.ReadFile(raw)
			if err != nil {
				return nil, fmt.Errorf("--set-file %q: %w", a, err)
			}
			val = string(b)
		}
		src := Source{Flag: kind.flag() + " " + a}
		if err := v.setPath(segs, val, src); err != nil {
			return nil, fmt.Errorf("%s %q: %w", kind.flag(), a, err)
		}
	}
	return v, nil
}

func infer(s string) any {
	switch s {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	}
	if intRe.MatchString(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	}
	return s
}

func (v *Values) setPath(segs []segment, val any, src Source) error {
	if len(segs) == 0 || segs[0].isIdx {
		return fmt.Errorf("path must start with a key")
	}
	out, err := setIn(v.Data, segs, val)
	if err != nil {
		return err
	}
	v.Data = out.(map[string]any)
	v.Prov[segPath(segs)] = src
	return nil
}

func segPath(segs []segment) string {
	path := ""
	for _, s := range segs {
		if s.isIdx {
			path = Index(path, s.index)
		} else {
			path = Key(path, s.key)
		}
	}
	return path
}

// maxSetIndex bounds list growth from --set a[N]=x.
const maxSetIndex = 10000

func setIn(container any, segs []segment, val any) (any, error) {
	if len(segs) == 0 {
		return val, nil
	}
	s, rest := segs[0], segs[1:]
	if s.isIdx {
		if s.index > maxSetIndex {
			return nil, fmt.Errorf("list index %d too large", s.index)
		}
		l, _ := container.([]any)
		for len(l) <= s.index {
			l = append(l, nil)
		}
		e, err := setIn(l[s.index], rest, val)
		if err != nil {
			return nil, err
		}
		l[s.index] = e
		return l, nil
	}
	m, ok := container.(map[string]any)
	if !ok {
		m = map[string]any{}
	}
	e, err := setIn(m[s.key], rest, val)
	if err != nil {
		return nil, err
	}
	m[s.key] = e
	return m, nil
}

func parsePath(s string) ([]segment, error) {
	var segs []segment
	for _, part := range splitUnescaped(s, '.') {
		key := part
		var idxs []int
		for {
			j := strings.LastIndex(key, "[")
			if j < 0 || !strings.HasSuffix(key, "]") || strings.HasSuffix(key, `\]`) {
				break
			}
			n, err := strconv.Atoi(key[j+1 : len(key)-1])
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid list index in %q", part)
			}
			idxs = append([]int{n}, idxs...)
			key = key[:j]
		}
		key = unescape(key)
		if key == "" {
			return nil, fmt.Errorf("empty key in path %q", s)
		}
		segs = append(segs, segment{key: key})
		for _, n := range idxs {
			segs = append(segs, segment{index: n, isIdx: true})
		}
	}
	return segs, nil
}

func splitUnescaped(s string, sep byte) []string { return splitUnescapedN(s, sep, -1) }

func splitUnescapedN(s string, sep byte, n int) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == sep && (n < 0 || len(out) < n-1) {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func unescape(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}
