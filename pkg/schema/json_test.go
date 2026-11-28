package schema

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	jsv "github.com/santhosh-tekuri/jsonschema/v6"
)

// compileExported checks that an exported schema is valid JSON Schema
// 2020-12 (the compiler validates it against the meta-schema).
func compileExported(t *testing.T, data []byte) *jsv.Schema {
	t.Helper()
	doc, err := jsv.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	c := jsv.NewCompiler()
	if err := c.AddResource("mem://s.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("mem://s.json")
	if err != nil {
		t.Fatalf("exported schema doesn't compile: %v\n%s", err, data)
	}
	return s
}

func TestExportJSON(t *testing.T) {
	sch, err := compile(t, testSchema)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ExportJSON(sch)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := ExportJSON(sch)
	if !bytes.Equal(out, again) || !bytes.HasSuffix(out, []byte("}\n")) {
		t.Fatal("export is not deterministic or lacks the trailing newline")
	}
	js := compileExported(t, out)

	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["$schema"] != Draft || doc["additionalProperties"] != false {
		t.Errorf("root: %v", doc)
	}
	if got := doc["required"]; !reflect.DeepEqual(got, []any{"required"}) {
		t.Errorf("required = %v, want [required]", got)
	}
	p := doc["properties"].(map[string]any)
	check := func(field, key string, want any) {
		t.Helper()
		if got := p[field].(map[string]any)[key]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s.%s = %#v, want %#v", field, key, got, want)
		}
	}
	check("replicas", "type", "integer")
	check("replicas", "maximum", 10.0)
	check("replicas", "default", 1.0)
	check("host", KeyFormat, "hostname")
	check("host", KeyOptional, true)
	check("pw", "writeOnly", true)
	check("old", "deprecated", true)
	check("old", KeyDeprecated, "use name")
	check("res", KeyK8sType, "core/v1.ResourceRequirements")
	check("res", "$ref", "#/$defs/io.k8s.api.core.v1.ResourceRequirements")
	check("free", "additionalProperties", true)
	check("env", "additionalProperties", map[string]any{"type": "string"})
	if _, ok := p["either"].(map[string]any)["anyOf"]; !ok {
		t.Error("one_of should export as anyOf")
	}
	if _, ok := doc["$defs"].(map[string]any)["io.k8s.api.core.v1.ResourceClaim"]; !ok {
		t.Error("nested Kubernetes types should be in $defs")
	}

	// Values piri accepts (defaults filled) are valid for the export.
	res := apply(t, sch, "required: x\nname: abc\neither: 3\nres: {requests: {cpu: 100m}}\n")
	if len(res.Errors) > 0 {
		t.Fatal(res.Errors)
	}
	if err := js.Validate(toJSONValue(t, res.Data)); err != nil {
		t.Errorf("defaulted values don't validate against the export: %v", err)
	}
	if err := js.Validate(toJSONValue(t, map[string]any{"required": "x", "replicas": 11})); err == nil {
		t.Error("replicas 11 should fail the exported maximum")
	}
}

func toJSONValue(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	x, err := jsv.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// An exported schema read back as values.schema.json behaves like the original.
func TestExportRoundTrip(t *testing.T) {
	sch, err := compile(t, testSchema)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ExportJSON(sch)
	if err != nil {
		t.Fatal(err)
	}
	back, err := FromJSON("values.schema.json", out)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := ExportJSON(back); !bytes.Equal(again, out) {
		t.Error("a values.schema.json package should export its file unchanged")
	}
	for _, in := range []string{
		"required: x\n",
		"required: x\nreplicas: 3\nopt: {}\nres: {limits: null}\nnested: {enabled: true}\n",
		"required: x\nreplicas: 30\nmode: c\nnope: 1\n",
		"tags: [a, a]\n",
	} {
		a, b := apply(t, sch, in), apply(t, back, in)
		if !reflect.DeepEqual(a.Data, b.Data) {
			t.Errorf("%q: data differs:\nstar: %v\njson: %v", in, a.Data, b.Data)
		}
		if msgs(a.Errors) != msgs(b.Errors) {
			t.Errorf("%q: errors differ:\nstar: %s\njson: %s", in, msgs(a.Errors), msgs(b.Errors))
		}
	}
}

func msgs(ps []Problem) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Error())
	}
	return strings.Join(out, "\n")
}

const handWritten = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "replicas": {"type": "integer", "minimum": 0, "default": 1, "description": "Pods."},
    "image": {
      "type": "object",
      "properties": {
        "repo": {"type": "string", "default": "nginx"},
        "tag": {"type": "string"}
      }
    },
    "mode": {"enum": ["a", "b"], "default": "a"},
    "port": {"$ref": "#/$defs/port", "default": 80},
    "labels": {"type": "object", "additionalProperties": {"type": "string"}, "default": {"z": "1", "a": "2"}},
    "ratio": {"type": "number", "exclusiveMaximum": 1},
    "name": {"type": "string", "minLength": 2},
    "extra": {"type": "object", "patternProperties": {"^x-": {"type": "string"}}},
    "auth": {
      "type": "object",
      "properties": {"user": {"type": "string"}, "password": {"type": "string", "writeOnly": true}},
      "allOf": [{"if": {"required": ["user"]}, "then": {"required": ["password"]}}]
    },
    "pick": {"oneOf": [{"type": "integer"}, {"type": "number"}]},
    "free": {"type": "object"}
  },
  "required": ["name"],
  "$defs": {"port": {"type": "integer", "minimum": 1, "maximum": 65535}}
}`

func TestFromJSON(t *testing.T) {
	sch, err := FromJSON("values.schema.json", []byte(handWritten))
	if err != nil {
		t.Fatal(err)
	}
	if !sch.IsJSON() || sch.json.validator == nil {
		t.Fatal("exclusiveMaximum, patternProperties and allOf need the validator")
	}
	res := apply(t, sch, "name: ab\n")
	if len(res.Errors) > 0 {
		t.Fatal(res.Errors)
	}
	want := map[string]any{
		"name": "ab", "replicas": int64(1), "mode": "a", "port": int64(80),
		"image":  map[string]any{"repo": "nginx"},
		"labels": map[string]any{"z": "1", "a": "2"},
		"auth":   map[string]any{}, "extra": map[string]any{},
	}
	if !reflect.DeepEqual(res.Data, want) {
		t.Errorf("data = %v\nwant   %v", res.Data, want)
	}
	if got := res.Order[".labels"]; !reflect.DeepEqual(got, []string{"z", "a"}) {
		t.Errorf("default map order = %v, want the file's order", got)
	}
	if sch.Fields["replicas"].Doc != "Pods." || !sch.Fields["auth"].Fields["password"].Sensitive {
		t.Error("description and writeOnly should carry over")
	}

	cases := []struct{ in, want string }{
		{"{}", `.name: required value is missing`},
		{"name: a\n", `.name: must be at least 2 characters (from v.yaml:1)`},
		{"name: ab\nreplica: 2\n", `.replica: unknown key`},
		{"name: ab\nport: 70000\n", `.port: must be <= 65535`},
		{"name: ab\nmode: c\n", `.mode: "c" is not one of "a", "b"`},
		{"name: ab\nratio: 1\n", `.ratio: exclusiveMaximum: got 1, want 1 (from v.yaml:2)`},
		{"name: ab\nextra: {x-a: 1}\n", `.extra.x-a: got number, want string (from v.yaml:2)`},
		{"name: ab\nauth: {user: u}\n", `.auth: missing property 'password' (from v.yaml:2)`},
		{"name: ab\npick: 1\n", `.pick: 'oneOf' failed, subschemas 0, 1 matched`},
		{"name: ab\nimage: {repo: x, tagg: y}\n", `.image.tagg: unknown key`},
	}
	for _, c := range cases {
		got := msgs(apply(t, sch, c.in).Errors)
		if !strings.Contains(got, c.want) {
			t.Errorf("%q: errors\n%s\nwant %s", c.in, got, c.want)
		}
	}
	// Free-form objects and patternProperties accept other keys.
	if r := apply(t, sch, "name: ab\nfree: {a: 1}\nextra: {y: 1}\n"); len(r.Errors) > 0 {
		t.Errorf("free-form keys rejected: %v", r.Errors)
	}
}

func TestFromJSONErrors(t *testing.T) {
	for _, c := range []struct{ doc, want string }{
		{`[]`, "must be a JSON object"},
		{`{"type": "string"}`, "top-level schema must be an object"},
		{`{"properties": {"a": {"$ref": "https://example.com/s.json"}}}`, "only local references"},
		{`{"properties": {"a": {"$ref": "#/$defs/n"}}, "$defs": {"n": {"properties": {"x": {"$ref": "#/$defs/n"}}}}}`, "recursive $ref"},
		{`{"properties": {"a": {"type": "integer", "default": "x"}}}`, "invalid default: want int, got string"},
		{`{"properties": {"a": {"type": "string", "pattern": "(?=x)"}}}`, "RE2"},
		{`{"properties": {"a": {"type": "string", "x-piri-format": "nope"}}}`, "unknown x-piri-format"},
		{`{"properties": {"a": {"$ref": "#/$defs/missing"}}}`, `"$defs" not found`},
	} {
		_, err := FromJSON("values.schema.json", []byte(c.doc))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.doc, err, c.want)
		}
	}
}

// Without unmodeled keywords there is no validator.
func TestFromJSONNoValidator(t *testing.T) {
	sch, err := FromJSON("v.json", []byte(`{"type": "object", "properties": {"a": {"type": "string", "default": "x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if sch.json.validator != nil {
		t.Error("a plain schema shouldn't need the full validator")
	}
}
