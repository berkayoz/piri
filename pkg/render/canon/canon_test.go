package canon

import "testing"

func TestYAMLShape(t *testing.T) {
	v := map[string]any{
		"b": []any{map[string]any{"x": int64(1), "y": "on"}, "yes"},
		"a": "line1\nline2\n",
		"c": map[string]any{},
		"d": []any{},
		"e": "123",
		"f": 1.5,
		"g": float64(2),
		"h": "a very long string that goes on and on and on and on and on and on and on and on and on and on and on and on and on",
		"i": "",
		"j": "null",
	}
	got, err := YAML(v)
	if err != nil {
		t.Fatal(err)
	}
	want := `a: |
  line1
  line2
b:
  - x: 1
    y: "on"
  - "yes"
c: {}
d: []
e: "123"
f: 1.5
g: 2.0
h: a very long string that goes on and on and on and on and on and on and on and on and on and on and on and on and on
i: ""
j: "null"
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
