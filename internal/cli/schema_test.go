package cli

import (
	"os"
	"strings"
	"testing"
)

func TestSchemaExport(t *testing.T) {
	out, stderr, code := run(t, "schema", "export", "../../examples/webapp")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	want, err := os.ReadFile("../../pkg/render/testdata/schemas/webapp.json")
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Errorf("piri schema export differs from pkg/render/testdata/schemas/webapp.json")
	}
	if _, stderr, code := run(t, "schema", "export", "../../examples/monitoring"); code != 1 || !strings.Contains(stderr, "library package") {
		t.Errorf("library: exit %d: %s", code, stderr)
	}
}
