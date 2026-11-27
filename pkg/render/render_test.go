package render

import (
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"piri.dev/piri/pkg/testcase"
)

var update = flag.Bool("update", false, "rewrite golden files")

const examplePkg = "../../examples/webapp"

// TestExampleGolden is the M0 exit criterion: the example package renders to
// exactly the checked-in output, and identically on repeated renders.
func TestExampleGolden(t *testing.T) {
	cases, err := testcase.Discover(examplePkg)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases found")
	}
	for _, c := range cases {
		if c.ExpectError != "" {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			req := Request{PackageDir: examplePkg, ValuesFiles: []string{c.Path}, ReleaseName: c.Release, Namespace: c.Namespace, KubeVersion: c.Kube}
			first := renderYAML(t, req)
			for i := 0; i < 3; i++ {
				if again := renderYAML(t, req); again != first {
					t.Fatalf("render %d differs from the first render", i+2)
				}
			}
			golden := filepath.Join("testdata", "webapp-"+c.Name+".yaml")
			if *update {
				if err := os.WriteFile(golden, []byte(first), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test ./pkg/render -update)", err)
			}
			if string(want) != first {
				t.Errorf("output differs from %s (run go test ./pkg/render -update to accept):\n%s", golden, diffLines(string(want), first))
			}
		})
	}
}

func TestExampleExpectedErrors(t *testing.T) {
	cases, err := testcase.Discover(examplePkg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.ExpectError == "" {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			_, err := Render(Request{PackageDir: examplePkg, ValuesFiles: []string{c.Path}})
			if err == nil || !strings.Contains(err.Error(), c.ExpectError) {
				t.Fatalf("want error containing %q, got %v", c.ExpectError, err)
			}
		})
	}
}

func renderYAML(t *testing.T, req Request) string {
	t.Helper()
	res, err := Render(req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := res.YAML(OutputOptions{SourceComments: true})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func diffLines(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return "first difference at line " + strconv.Itoa(i+1) + ":\n  want: " + wl + "\n  got:  " + gl
		}
	}
	return ""
}
