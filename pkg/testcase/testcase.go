// Package testcase reads values snapshot cases (tests/values/*.yaml) and their
// `# piri:test` directives. Used by `piri lint` now and `piri test` in M1.
package testcase

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Dir is where values cases live, relative to the package root.
const Dir = "tests/values"

// Case is one values file plus its directives.
type Case struct {
	Name        string // file name without extension
	Path        string
	Release     string
	Namespace   string
	Kube        string
	ExpectError string
	// APIVersions are extra APIs the profile serves (api-versions=a,b).
	APIVersions []string
}

// Discover lists the cases of a package, sorted by name.
func Discover(pkgDir string) ([]*Case, error) {
	matches, err := filepath.Glob(filepath.Join(pkgDir, Dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	var out []*Case
	for _, m := range matches {
		c, err := Parse(m)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// Parse reads the directives in the leading comment block of a case file:
//
//	# piri:test release=myapp namespace=web kube=1.34
//	# piri:test expect-error="ingress.host is required"
//	# piri:test api-versions=monitoring.coreos.com/v1/ServiceMonitor
func Parse(path string) (*Case, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Case{Name: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), Path: path}
	sc := bufio.NewScanner(bytes.NewReader(data))
	line := 0
	for sc.Scan() {
		line++
		t := strings.TrimSpace(sc.Text())
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "#") {
			break
		}
		t = strings.TrimSpace(strings.TrimPrefix(t, "#"))
		if !strings.HasPrefix(t, "piri:test") {
			continue
		}
		kvs, err := splitDirectives(strings.TrimSpace(strings.TrimPrefix(t, "piri:test")))
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %v", path, line, err)
		}
		for _, kv := range kvs {
			switch kv[0] {
			case "release":
				c.Release = kv[1]
			case "namespace":
				c.Namespace = kv[1]
			case "kube":
				c.Kube = kv[1]
			case "expect-error":
				c.ExpectError = kv[1]
			case "api-versions":
				for _, a := range strings.Split(kv[1], ",") {
					if a = strings.TrimSpace(a); a != "" {
						c.APIVersions = append(c.APIVersions, a)
					}
				}
			default:
				return nil, fmt.Errorf("%s:%d: unknown piri:test directive %q", path, line, kv[0])
			}
		}
	}
	return c, nil
}

func splitDirectives(s string) ([][2]string, error) {
	var out [][2]string
	for len(s) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("expected key=value in %q", s)
		}
		key := s[:eq]
		s = s[eq+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			q, err := strconv.QuotedPrefix(s)
			if err != nil {
				return nil, fmt.Errorf("bad quoted value for %s: %v", key, err)
			}
			val, _ = strconv.Unquote(q)
			s = s[len(q):]
		} else if sp := strings.IndexByte(s, ' '); sp >= 0 {
			val, s = s[:sp], s[sp:]
		} else {
			val, s = s, ""
		}
		out = append(out, [2]string{key, val})
		s = strings.TrimLeft(s, " ")
	}
	return out, nil
}
