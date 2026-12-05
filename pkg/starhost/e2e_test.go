package starhost

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// End to end, with the language server: piri starlark-host install
// registers piri, and starlark-lsp hosts and check use its driver. Set
// PIRI_STARLARK_LSP to a starlark-lsp binary to run it.
func TestStarlarkLSP(t *testing.T) {
	lsp := os.Getenv("PIRI_STARLARK_LSP")
	if lsp == "" {
		t.Skip("set PIRI_STARLARK_LSP to a starlark-lsp binary")
	}
	// Build with the caller's Go caches, then isolate the user's
	// directories.
	goEnv := os.Environ()
	for _, v := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		out, err := exec.Command("go", "env", v).Output()
		if err != nil {
			t.Fatal(err)
		}
		goEnv = append(goEnv, v+"="+strings.TrimSpace(string(out)))
	}
	isolate(t)
	bin := filepath.Join(t.TempDir(), "piri")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/piri")
	build.Env = goEnv
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	hosts := os.Getenv("STARLARK_HOSTS_PATH")
	run := func(name string, args ...string) (string, int) {
		t.Helper()
		var out bytes.Buffer
		cmd := exec.Command(name, args...)
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return out.String(), 0
		case errors.As(err, &ee):
			return out.String(), ee.ExitCode()
		}
		t.Fatalf("%s: %v", name, err)
		return "", 0
	}
	if out, code := run(bin, "starlark-host", "install", "--dir", hosts); code != 0 {
		t.Fatalf("install: %s", out)
	}
	if out, code := run(lsp, "hosts"); code != 0 || !strings.Contains(out, "\tpiri\n") || !strings.Contains(out, bin+" starlark-host") {
		t.Fatalf("starlark-lsp hosts: exit %d\n%s", code, out)
	}

	// The real examples: no findings, and nothing written into them.
	examples, _ := filepath.Abs(filepath.Join("..", "..", "examples"))
	before := tree(t, examples)
	if out, code := run(lsp, "hosts", filepath.Join(examples, "webapp")); code != 0 || !strings.Contains(out, "host project: "+filepath.Join(examples, "webapp")+" (host piri") || !strings.Contains(out, `"interfaceVersion": 1`) {
		t.Errorf("starlark-lsp hosts webapp: exit %d\n%s", code, out)
	}
	ents, _ := os.ReadDir(examples)
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if out, code := run(lsp, "check", filepath.Join(examples, e.Name())); code != 0 {
			t.Errorf("check %s: exit %d\n%s", e.Name(), code, out)
		}
	}
	if after := tree(t, examples); !slices.Equal(before, after) {
		t.Errorf("the examples changed:\n%s", diffLines(before, after))
	}

	// Type errors are reported where they are.
	ex := copyExamples(t)
	web := filepath.Join(ex, "webapp", "lib", "web.star")
	data, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), "        metadata = {\"name\": name, \"labels\": labels},\n        spec = {\n            \"replicas\": v.replicas,",
		"        metadatta = {\"name\": name, \"labels\": labels},\n        spec = {\n            \"replicas\": v.replicaz,", 1)
	if src == string(data) {
		t.Fatal("web.star changed; update the test")
	}
	writeFile(t, web, src)
	line := strings.Count(src[:strings.Index(src, "metadatta")], "\n") + 1
	out, code := run(lsp, "check", filepath.Join(ex, "webapp"))
	for _, want := range []string{
		web + ":" + strconv.Itoa(line) + ":9: 'Deployment()' got unexpected keyword argument: metadatta (did you mean 'metadata'?)",
		web + ":" + strconv.Itoa(line+2) + ":26: 'v' of type 'Values' does not have field 'replicaz' (did you mean 'replicas'?)",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("check: want %s", want)
		}
	}
	if code != 1 || strings.Count(out, "\n") != 2 {
		t.Errorf("check: exit %d\n%s", code, out)
	}
}
