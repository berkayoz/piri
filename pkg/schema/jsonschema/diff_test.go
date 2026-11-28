package jsonschema

import (
	"strings"
	"testing"
)

const oldSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "replicas": {"type": "integer", "minimum": 0, "maximum": 10, "default": 1},
    "name": {"type": "string", "maxLength": 20},
    "mode": {"enum": ["a", "b"], "default": "a"},
    "port": {"type": "integer"},
    "count": {"type": "integer"},
    "tags": {"type": "array", "items": {"type": "string"}},
    "labels": {"type": "object", "additionalProperties": {"type": "string"}},
    "extra": {"type": "object", "additionalProperties": true, "properties": {}},
    "res": {"$ref": "#/$defs/res", "x-piri-k8s-type": "core/v1.ResourceRequirements"},
    "pw": {"type": "string", "writeOnly": true, "default": "a"},
    "either": {"anyOf": [{"type": "integer"}, {"type": "string"}]},
    "old": {"type": "string"}
  },
  "required": ["name"],
  "$defs": {"res": {"type": "object", "additionalProperties": false, "properties": {"cpu": {"type": "string"}}}}
}`

const newSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "replicas": {"type": "integer", "minimum": 1, "maximum": 20, "default": 2},
    "name": {"type": "string", "maxLength": 10},
    "mode": {"enum": ["a", "c"], "default": "a"},
    "port": {"type": "string"},
    "count": {"type": "number"},
    "tags": {"type": "array", "items": {"type": "string"}, "uniqueItems": true},
    "labels": {"type": "object", "additionalProperties": {"type": "integer"}},
    "extra": {"type": "object", "additionalProperties": false, "properties": {}},
    "res": {"$ref": "#/$defs/res2", "x-piri-k8s-type": "core/v1.ResourceRequirements"},
    "pw": {"type": "string", "writeOnly": true, "default": "b"},
    "either": {"anyOf": [{"type": "integer"}]},
    "renamed": {"type": "string"},
    "token": {"type": "string"},
    "opt": {"type": "boolean", "default": false}
  },
  "required": ["name", "token"],
  "$defs": {"res2": {"type": "object", "additionalProperties": false, "properties": {"cpu": {"type": "string"}, "gpu": {"type": "string"}}}}
}`

func TestDiff(t *testing.T) {
	changes, err := Diff([]byte(oldSchema), []byte(newSchema))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range changes {
		got = append(got, c.String())
	}
	want := []string{
		"compatible: .count: type widened from integer to number",
		"breaking: .either: anyOf alternative 2 removed or changed",
		"breaking: .extra: no longer accepts additional keys",
		"breaking: .labels[*]: type changed from string to integer",
		"breaking: .mode: no longer allows \"b\"",
		"compatible: .mode: now also allows \"c\"",
		"breaking: .name: maxLength changed from 20 to 10",
		"breaking: .old: removed (renamed to .renamed?)",
		"compatible: .opt: added",
		"breaking: .port: type changed from integer to string",
		"behavior: .pw: default changed",
		"compatible: .renamed: added",
		"breaking: .replicas: minimum changed from 0 to 1",
		"behavior: .replicas: default changed from 1 to 2",
		"compatible: .replicas: maximum changed from 10 to 20",
		"compatible: .res.gpu: added",
		"breaking: .tags: items must now be unique",
		"breaking: .token: added as a required value",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if MaxLevel(changes) != Breaking {
		t.Error("MaxLevel should be breaking")
	}
	if cs, _ := Diff([]byte(newSchema), []byte(newSchema)); len(cs) != 0 {
		t.Errorf("self-diff: %v", cs)
	}
	if _, err := Diff([]byte("{"), []byte(newSchema)); err == nil {
		t.Error("want an error for invalid JSON")
	}
}

// Recursive definitions terminate.
func TestDiffRecursive(t *testing.T) {
	s := `{"type": "object", "properties": {"n": {"$ref": "#/$defs/n"}},
	  "$defs": {"n": {"type": "object", "properties": {"next": {"$ref": "#/$defs/n"}, "v": {"type": "%s"}}}}}`
	cs, err := Diff([]byte(strings.Replace(s, "%s", "string", 1)), []byte(strings.Replace(s, "%s", "integer", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) == 0 || cs[0].Path != ".n.next.v" && cs[0].Path != ".n.v" {
		t.Errorf("changes: %v", cs)
	}
}
