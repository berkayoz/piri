package jsonschema

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var update = flag.Bool("update", false, "rewrite golden files")

// TestValuesYAMLGolden generates values.yaml from the exported schemas of
// examples (pkg/render/testdata/schemas). Refresh with
// go test ./pkg/schema/jsonschema -update. Every example's schema also
// diffs clean against itself and generates a values.yaml.
func TestValuesYAMLGolden(t *testing.T) {
	for _, name := range []string{"webapp", "podinfo", "metrics-server", "cert-manager"} {
		data, err := os.ReadFile(filepath.Join("../../render/testdata/schemas", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if cs, err := Diff(data, data); err != nil || len(cs) > 0 {
			t.Errorf("%s: self-diff: %v %v", name, cs, err)
		}
		if name == "metrics-server" || name == "cert-manager" {
			if _, err := ValuesYAML(data, ""); err != nil {
				t.Error(err)
			}
			continue
		}
		out, err := ValuesYAML(data, "https://example.com/"+name+".json")
		if err != nil {
			t.Fatal(err)
		}
		var x any
		if err := yaml.Unmarshal(out, &x); err != nil {
			t.Errorf("%s: generated values.yaml isn't valid YAML: %v", name, err)
		}
		golden := filepath.Join("testdata", name+"-values.yaml")
		if *update {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(golden, out, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("%v (run with -update)", err)
		}
		if string(want) != string(out) {
			t.Errorf("%s differs from %s (run go test ./pkg/schema/jsonschema -update):\n%s", name, golden, out)
		}
	}
}

func TestValuesYAML(t *testing.T) {
	const s = `{
  "type": "object",
  "properties": {
    "replicas": {"type": "integer", "default": 1, "description": "Number of pods.\nAt least one."},
    "password": {"type": "string", "default": "hunter2", "writeOnly": true},
    "host": {"type": "string"},
    "name": {"type": "string"},
    "mode": {"enum": ["a", "b"], "default": "a"},
    "old": {"type": "string", "deprecated": true, "x-piri-deprecated": "use mode"},
    "image": {"type": "object", "default": {"tag": "v2"}, "properties": {
      "repo": {"type": "string", "default": "nginx"},
      "tag": {"type": "string", "default": "v1"}
    }},
    "dotted.key": {"type": "boolean", "default": true},
    "res": {"x-piri-k8s-type": "core/v1.ResourceRequirements", "type": "object", "properties": {"limits": {}}, "default": {"limits": {"memory": "1Gi"}}}
  },
  "required": ["name"]
}`
	out, err := ValuesYAML([]byte(s), "schema.json")
	if err != nil {
		t.Fatal(err)
	}
	want := `# yaml-language-server: $schema=schema.json

dotted.key: true

# (optional)
# host: ""

image:
  repo: nginx
  tag: v2

# One of: "a", "b"
mode: a

# (required)
# name: ""

# Deprecated: use mode
# (optional)
# old: ""

# (sensitive; the default is not shown)
# password: ""

# Number of pods.
# At least one.
replicas: 1

res:
  limits:
    memory: 1Gi
`
	if string(out) != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	if strings.Contains(string(out), "hunter2") {
		t.Error("sensitive default leaked")
	}
}
