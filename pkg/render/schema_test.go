package render

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	jsv "github.com/santhosh-tekuri/jsonschema/v6"

	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/values"
)

// TestExampleSchemas checks the exported JSON Schema of every application
// example against testdata/schemas (go test ./pkg/render -run
// TestExampleSchemas -update to accept changes). The export is a pushed
// OCI layer, so it must be byte-stable.
func TestExampleSchemas(t *testing.T) {
	for _, name := range []string{"webapp", "podinfo", "metrics-server", "cert-manager"} {
		t.Run(name, func(t *testing.T) {
			req := Request{PackageDir: filepath.Join("../../examples", name)}
			out, err := ExportSchema(req)
			if err != nil {
				t.Fatal(err)
			}
			again, err := ExportSchema(req)
			if err != nil || !bytes.Equal(out, again) {
				t.Fatalf("export differs between runs (err %v)", err)
			}
			golden := filepath.Join("testdata", "schemas", name+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, out, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test ./pkg/render -run TestExampleSchemas -update)", err)
			}
			if !bytes.Equal(want, out) {
				t.Errorf("export differs from %s (run go test ./pkg/render -run TestExampleSchemas -update to accept):\n%s", golden, diffLines(string(want), string(out)))
			}
			// Reading the export back gives a schema that accepts the defaults.
			back, err := schema.FromJSON(name+".json", out)
			if err != nil {
				t.Fatal(err)
			}
			native, err := Schema(req)
			if err != nil {
				t.Fatal(err)
			}
			a, b := schema.Apply(native, values.New()), schema.Apply(back, values.New())
			if len(a.Errors)+len(b.Errors) > 0 {
				t.Fatalf("defaults don't validate: star %v, json %v", a.Errors, b.Errors)
			}
			if !reflect.DeepEqual(a.Data, b.Data) {
				t.Errorf("defaults differ after a round trip through JSON Schema:\nstar: %v\njson: %v", a.Data, b.Data)
			}
			// The export is valid 2020-12 and accepts the defaulted values.
			doc, err := jsv.UnmarshalJSON(bytes.NewReader(out))
			if err != nil {
				t.Fatal(err)
			}
			c := jsv.NewCompiler()
			if err := c.AddResource("mem://"+name+".json", doc); err != nil {
				t.Fatal(err)
			}
			js, err := c.Compile("mem://" + name + ".json")
			if err != nil {
				t.Fatalf("export isn't valid JSON Schema: %v", err)
			}
			data, _ := json.Marshal(a.Data)
			inst, _ := jsv.UnmarshalJSON(bytes.NewReader(data))
			if err := js.Validate(inst); err != nil {
				t.Errorf("defaulted values don't validate against the export: %v", err)
			}
		})
	}
}

const jsonSchemaPkg = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "name": {"type": "string", "default": "web", "description": "Name."},
    "replicas": {"type": "integer", "minimum": 1, "default": 2},
    "auth": {
      "type": "object",
      "properties": {"user": {"type": "string"}, "password": {"type": "string", "writeOnly": true}},
      "dependentRequired": {"user": ["password"]}
    }
  }
}
`

func TestValuesSchemaJSONPackage(t *testing.T) {
	dir := pkg(t, map[string]string{
		"values.schema.json": jsonSchemaPkg,
		"main.star": `def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": ctx.values.name},
             "data": {"replicas": str(ctx.values.replicas), "user": ctx.values.auth.user or ""}}]
`,
	})
	res, err := Render(Request{PackageDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	out, err := res.YAML(OutputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"name: web", `replicas: "2"`, `user: ""`} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}

	vf := filepath.Join(dir, "v.yaml")
	os.WriteFile(vf, []byte("replicas: 0\nauth:\n  user: u\n"), 0o644)
	wantErr(t, renderErr(t, Request{PackageDir: dir, ValuesFiles: []string{vf}}),
		".replicas: must be >= 1, got 0", "v.yaml:1",
		".auth: properties 'password' required, if 'user' exists", "v.yaml:3")
	os.WriteFile(vf, []byte("nme: x\n"), 0o644)
	wantErr(t, renderErr(t, Request{PackageDir: dir, ValuesFiles: []string{vf}}), `unknown key ".nme"`, `did you mean "name"?`)

	// The package exports its file, canonicalized.
	exp, err := ExportSchema(Request{PackageDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(exp, []byte(`"dependentRequired": {`)) || !bytes.HasSuffix(exp, []byte("}\n")) {
		t.Errorf("export:\n%s", exp)
	}

	// Both schema files: an error.
	os.WriteFile(filepath.Join(dir, "schema.star"), []byte("load(\"@std//schema\", \"s\")\nschema = s.object()\n"), 0o644)
	wantErr(t, renderErr(t, Request{PackageDir: dir}), "both schema.star and values.schema.json exist")
}

// A schema.star package can embed a dependency that ships values.schema.json.
func TestDepWithJSONSchema(t *testing.T) {
	dir := tree(t, map[string]string{
		"a/piri.yaml": manifestYAML("a", "application", "  dependencies:\n    - name: b\n      path: ../b\n"),
		"a/schema.star": `load("@std//schema", "s")
schema = s.object(b = s.dep("b", default = {"replicas": 3}))
`,
		"a/main.star": `def main(ctx):
    return [ctx.deps.b.render(values = ctx.values.b.to_dict())]
`,
		"b/piri.yaml":          manifestYAML("b", "application", ""),
		"b/values.schema.json": jsonSchemaPkg,
		"b/main.star": `def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": ctx.values.name}, "data": {"r": str(ctx.values.replicas)}}]
`,
	})
	a := filepath.Join(dir, "a")
	res, err := Render(Request{PackageDir: a})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := res.YAML(OutputOptions{})
	if !strings.Contains(out, `r: "3"`) {
		t.Errorf("s.dep default not applied:\n%s", out)
	}
	vf := filepath.Join(dir, "v.yaml")
	os.WriteFile(vf, []byte("b:\n  auth: {user: u}\n"), 0o644)
	wantErr(t, renderErr(t, Request{PackageDir: a, ValuesFiles: []string{vf}}), ".b.auth: properties 'password' required")

	exp, err := ExportSchema(Request{PackageDir: a})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"$ref": "#/$defs/dep.b"`, `"dep.b": {`, `"x-piri-dep": "b"`} {
		if !bytes.Contains(exp, []byte(s)) {
			t.Errorf("export lacks %s:\n%s", s, exp)
		}
	}
	back, err := schema.FromJSON("a.json", exp)
	if err != nil {
		t.Fatalf("re-reading the export: %v", err)
	}
	_ = back
}
