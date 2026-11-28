package values

import (
	"reflect"
	"strings"
	"testing"
)

func mustParse(t *testing.T, name, src string) *Values {
	t.Helper()
	v, err := Parse(name, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMergeSemantics(t *testing.T) {
	base := mustParse(t, "a.yaml", "image:\n  repo: x\n  tag: \"1\"\nlist: [1, 2]\nkeep: true\ndrop: 1\n")
	over := mustParse(t, "b.yaml", "image:\n  tag: \"2\"\nlist: [3]\ndrop: null\n")
	base.Merge(over)
	want := map[string]any{
		"image": map[string]any{"repo": "x", "tag": "2"},
		"list":  []any{int64(3)},
		"keep":  true,
		"drop":  nil, // null marker, resolved by the schema stage
	}
	if !reflect.DeepEqual(base.Data, want) {
		t.Fatalf("merged = %#v", base.Data)
	}
	for path, src := range map[string]string{".image.repo": "a.yaml:2", ".image.tag": "b.yaml:2", ".list": "b.yaml:3", ".list[0]": "b.yaml:3", ".keep": "a.yaml:5"} {
		if s, _ := base.SourceOf(path); s.String() != src {
			t.Errorf("SourceOf(%s) = %s, want %s", path, s, src)
		}
	}
	if s, _ := base.SourceOf(".image.repo.deeper"); s.String() != "a.yaml:2" {
		t.Errorf("ancestor provenance = %s", s)
	}
}

func TestParseErrors(t *testing.T) {
	for src, want := range map[string]string{
		"- a\n":        "must be a mapping",
		"a: 1\na: 2\n": "duplicate key",
		"a: [\n":       "yaml",
	} {
		if _, err := Parse("f.yaml", []byte(src)); err == nil || !contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
	if v := mustParse(t, "e.yaml", "# only a comment\n"); len(v.Data) != 0 {
		t.Errorf("empty file = %v", v.Data)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0))
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestParseSet(t *testing.T) {
	for _, tc := range []struct {
		kind SetKind
		arg  string
		want map[string]any
		path string
	}{
		{SetInfer, "a.b=1", map[string]any{"a": map[string]any{"b": int64(1)}}, ".a.b"},
		{SetInfer, "a=true,b=x", map[string]any{"a": true, "b": "x"}, ".b"},
		{SetInfer, "a=null", map[string]any{"a": nil}, ".a"},
		{SetInfer, "a=007", map[string]any{"a": "007"}, ".a"},
		{SetString, "a=true", map[string]any{"a": "true"}, ".a"},
		{SetInfer, `ann.prometheus\.io/scrape=true`, map[string]any{"ann": map[string]any{"prometheus.io/scrape": true}}, `.ann["prometheus.io/scrape"]`},
		{SetInfer, `a=x\,y`, map[string]any{"a": "x,y"}, ".a"},
		{SetInfer, "list[1].name=b", map[string]any{"list": []any{nil, map[string]any{"name": "b"}}}, ".list[1].name"},
		{SetJSON, `a={"b":[1,2],"c":1.5}`, map[string]any{"a": map[string]any{"b": []any{int64(1), int64(2)}, "c": 1.5}}, ".a"},
	} {
		v, err := ParseSet(tc.kind, tc.arg)
		if err != nil {
			t.Errorf("%s: %v", tc.arg, err)
			continue
		}
		if !reflect.DeepEqual(v.Data, tc.want) {
			t.Errorf("%s: data = %#v, want %#v", tc.arg, v.Data, tc.want)
		}
		if _, ok := v.Prov[tc.path]; !ok {
			t.Errorf("%s: no provenance at %s (have %v)", tc.arg, tc.path, v.Prov)
		}
	}
	for _, bad := range []string{"novalue", "=x", "a..b=1", "a[x]=1", "a[99999]=1"} {
		if _, err := ParseSet(SetInfer, bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

func TestNullFromSetResetsFileValue(t *testing.T) {
	v := mustParse(t, "a.yaml", "a: 1\nb: 2\n")
	s, _ := ParseSet(SetInfer, "a=null")
	v.Merge(s)
	if a, ok := v.Data["a"]; !ok || a != nil {
		t.Errorf("a should be a null marker: %v", v.Data)
	}
	if _, ok := StripNulls(v.Data).(map[string]any)["a"]; ok {
		t.Errorf("StripNulls kept a: %v", v.Data)
	}
}

func TestKeyOrderFollowsSources(t *testing.T) {
	base := mustParse(t, "a.yaml", "env:\n  ZED: 1\n  ALPHA: 2\n  MID: 3\n")
	over := mustParse(t, "b.yaml", "env:\n  NEW: 4\n  ALPHA: 5\n  MID: null\n")
	base.Merge(over)
	set, err := ParseSet(SetJSON, `extra={"z": 1, "a": {"y": 1, "b": 2}}`)
	if err != nil {
		t.Fatal(err)
	}
	base.Merge(set)
	for path, want := range map[string][]string{
		"":         {"env", "extra"},
		".env":     {"ZED", "ALPHA", "NEW"},
		".extra":   {"z", "a"},
		".extra.a": {"y", "b"},
	} {
		if got := OrderedKeys(mapAt(StripNulls(base.Data).(map[string]any), path), base.Order[path]); !reflect.DeepEqual(got, want) {
			t.Errorf("order of %q = %v, want %v", path, got, want)
		}
	}
}

func mapAt(m map[string]any, path string) map[string]any {
	switch path {
	case "":
		return m
	case ".env":
		return m["env"].(map[string]any)
	case ".extra":
		return m["extra"].(map[string]any)
	}
	return m["extra"].(map[string]any)["a"].(map[string]any)
}

func TestMergeKeys(t *testing.T) {
	v := mustParse(t, "m.yaml", `base: &base
  cpu: 1
  mem: 2
other: &other
  disk: 3
  cpu: 9
web:
  <<: [*base, *other]
  mem: 4
  name: web
`)
	web := v.Data["web"].(map[string]any)
	want := map[string]any{"cpu": int64(1), "mem": int64(4), "disk": int64(3), "name": "web"}
	if !reflect.DeepEqual(web, want) {
		t.Fatalf("web = %#v", web)
	}
	if got := OrderedKeys(web, v.Order[".web"]); !reflect.DeepEqual(got, []string{"cpu", "disk", "mem", "name"}) {
		t.Errorf("order = %v", got)
	}
	if s, _ := v.SourceOf(".web.cpu"); s.String() != "m.yaml:2" {
		t.Errorf("merged provenance = %s", s)
	}
	if _, err := Parse("bad.yaml", []byte("a:\n  <<: 3\n")); err == nil {
		t.Error("merge of a scalar should fail")
	}
}

func TestLeadingZeroWarning(t *testing.T) {
	v := mustParse(t, "z.yaml", "a: 010\nb: \"007\"\nc: 0\nd: 10\n")
	if len(v.Warnings) != 1 || v.Warnings[0].Source.String() != "z.yaml:1" || !strings.Contains(v.Warnings[0].Message, "integer 8") {
		t.Errorf("warnings = %+v", v.Warnings)
	}
}
