package lsp

import (
	"os"
	"strings"
	"testing"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/kubedata"
)

// Every stub of every bundled version parses, and its lines point at the
// right defs and fields.
func TestStubsParse(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	s := newServer(strings.NewReader(""), discard{}, nil)
	for _, minor := range kubedata.Available() {
		b, _ := kubedata.Load(minor)
		a := s.newAnalysis(s.stubModel(b.KubeVersion))
		for _, mod := range b.Modules() {
			st := a.k8sStub(mod)
			if st == nil {
				t.Fatalf("%s %s: no stub", minor, mod)
			}
			data, err := os.ReadFile(st.path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := eval.FileOptions.Parse(st.path, data, 0); err != nil {
				t.Fatalf("%s: %v", st.path, err)
			}
			lines := strings.Split(string(data), "\n")
			for name, l := range st.types {
				if !strings.HasPrefix(lines[l], "def "+name+"(") {
					t.Fatalf("%s: line %d of %s is %q", mod, l, name, lines[l])
				}
				for f, fl := range st.fields[name] {
					if !strings.Contains(lines[fl], f) {
						t.Fatalf("%s: line %d of %s.%s is %q", mod, fl, name, f, lines[fl])
					}
				}
			}
		}
	}
}

func TestK8sDefinition(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	head := "load(\"@k8s//apps/v1\", \"Deployment\")\nload(\"@k8s//networking.k8s.io/v1\", \"Ingress\")\n"
	line := func(locs []Location) string {
		t.Helper()
		if len(locs) != 1 {
			t.Fatalf("got %d locations", len(locs))
		}
		data, err := os.ReadFile(uriToPath(locs[0].URI))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(string(data), "\n")[locs[0].Range.Start.Line]
	}
	for _, tc := range []struct{ name, text, want string }{
		{"constructor", head + "x = Ingr|ess()", "def Ingress("},
		{"load symbol", "load(\"@k8s//networking.k8s.io/v1\", \"Ingr|ess\")", "def Ingress("},
		{"kwarg", head + "x = Deployment(sp|ec = {})", "    spec = None,  # DeploymentSpec"},
		{"dict key", head + "x = Deployment(spec = {\"repl|icas\": 1})", "    replicas = None,  # int32"},
		{"nested dict key", head + "x = Deployment(spec = {\"template\": {\"spec\": {\"containers\": [{\"ima|ge\": \"x\"}]}}})", "    image = None,  # string"},
		{"attribute", head + "x = Deployment()\ny = x.spec.temp|late", "    template = None,  # core/v1.PodTemplateSpec, required"},
		{"s.k8s type", "load(\"@std//schema\", \"s\")\nx = s.k8s(\"core/v1\", \"Resource|Requirements\")", "def ResourceRequirements("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := line(c.definition(web, tc.text)); got != tc.want {
				t.Errorf("line = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("module", func(t *testing.T) {
		locs := c.definition(web, "load(\"@k8s//networking.k8s.io/v|1\", \"Ingress\")")
		if len(locs) != 1 || !strings.HasSuffix(locs[0].URI, "/networking.k8s.io/v1.star") {
			t.Errorf("locations = %+v", locs)
		}
	})
	t.Run("values file", func(t *testing.T) {
		got := line(c.definition(example(t, "webapp/tests/values/new.yaml"), "resources:\n  lim|its:\n    memory: 1Gi\n"))
		if !strings.HasPrefix(got, "    limits = None,  # dict[string, quantity]") {
			t.Errorf("line = %q", got)
		}
	})
	t.Run("inside a stub", func(t *testing.T) {
		locs := c.definition(web, head+"x = Ingr|ess()")
		stubPath := uriToPath(locs[0].URI)
		data, _ := os.ReadFile(stubPath)
		src := string(data)
		i := strings.Index(src, "# IngressSpec") + 4
		got := line(c.definition(stubPath, src[:i]+"|"+src[i:]))
		if got != "def IngressSpec(" {
			t.Errorf("type in stub: %q", got)
		}
		i = strings.Index(src, "meta/v1.ObjectMeta") + 10
		got = line(c.definition(stubPath, src[:i]+"|"+src[i:]))
		if got != "def ObjectMeta(" {
			t.Errorf("qualified type in stub: %q", got)
		}
		if h := c.hover(stubPath, src[:i]+"|"+src[i:]); !strings.Contains(h, "ObjectMeta(**fields)") {
			t.Errorf("hover in stub:\n%s", h)
		}
	})
}
