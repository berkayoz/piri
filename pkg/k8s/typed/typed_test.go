package typed_test

import (
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/typed"
)

func run(t *testing.T, src string) (starlark.StringDict, error) {
	t.Helper()
	b, err := kubedata.Load("1.34")
	if err != nil {
		t.Fatal(err)
	}
	conv := typed.NewConverter(b)
	thread := &starlark.Thread{Load: func(_ *starlark.Thread, m string) (starlark.StringDict, error) {
		return conv.Module(strings.TrimPrefix(m, "@k8s//"))
	}}
	return starlark.ExecFileOptions(&syntax.FileOptions{}, thread, "t.star", src, nil)
}

func TestConstructorChecks(t *testing.T) {
	prelude := "load('@k8s//apps/v1', 'Deployment')\nload('@k8s//core/v1', 'Container', 'Service')\n"
	for src, want := range map[string]string{
		"Container(name = 'x', imagePullPolicyy = 'Always')":                        `unknown field "imagePullPolicyy" (did you mean "imagePullPolicy"?)`,
		"Container(name = 1)":                                                       "name: want string, got int",
		"Container('x')":                                                            "keyword arguments",
		"Container(name = 'x', resources = {'limits': {'cpu': 'lots'}})":            `resources.limits["cpu"]: invalid quantity "lots"`,
		"Container(name = 'x', ports = [{'containerPort': '80'}])":                  "ports[0].containerPort: want int, got string",
		"Container(name = 'x', ports = [None])":                                     "None is not allowed in lists",
		"Container(name = 'x', ports = [{'containerPort': 99999999999}])":           "out of int32 range",
		"Service(spec = {'ports': [{'port': 80, 'targetPort': True}]})":             "targetPort: want int or string, got bool",
		"Deployment(kind = 'StatefulSet')":                                          `kind: must be "Deployment"`,
		"Deployment(spec = {'template': {'spec': {'containers': [{'nme': 'x'}]}}})": `spec.template.spec.containers[0]: unknown field "nme" (did you mean "name"?)`,
		"Deployment(spec = 3)":                                                      "spec: want object (dict), got int",
	} {
		_, err := run(t, prelude+"x = "+src+"\n")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n  got  %v\n  want %q", src, err, want)
		}
	}
}

func TestCollectionChecks(t *testing.T) {
	prelude := "load('@k8s//core/v1', 'Container', 'ConfigMap')\nc = Container(name = 'x', ports = [], env = [])\nm = ConfigMap(metadata = {'name': 'm', 'labels': {}})\n"
	for src, want := range map[string]string{
		"c.ports.append({'containerPort': 'x'})":               "ports[0].containerPort: want int, got string",
		"c.ports.extend([{'containerPort': 1}, {'x': 1}])":     `ports[1]: unknown field "x"`,
		"c.ports.insert(0, {'protocl': 'TCP'})":                `ports[0]: unknown field "protocl" (did you mean "protocol"?)`,
		"c.env.append(None)":                                   "None is not allowed in lists",
		"c.ports.append({'containerPort': 1})\nc.ports[0] = 3": "ports[0]: want object (dict), got int",
		"m.metadata.labels['a'] = 1":                           `labels["a"]: want string, got int`,
		"m.metadata.labels.update(a = 'b', c = 2)":             `labels["c"]: want string, got int`,
		"m.metadata.labels.setdefault('a', True)":              `labels["a"]: want string, got bool`,
		"m.data = {}\nm.data[1] = 'x'":                         "keys must be strings",
	} {
		_, err := run(t, prelude+src+"\n")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n  got  %v\n  want %q", src, err, want)
		}
	}
	g, err := run(t, prelude+`
c.ports.append({"containerPort": 80})
c.ports.insert(0, {"containerPort": 81})
c.ports.extend([{"containerPort": 82}])
first = c.ports.pop(0).containerPort
m.metadata.labels["a"] = "b"
m.metadata.labels.update({"c": "d"})
kinds = (type(c.ports), type(m.metadata.labels), len(c.ports), "a" in m.metadata.labels)
joined = c.ports + [{"containerPort": 1}]
keys = sorted(m.metadata.labels.keys())
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := g["first"].String(); got != "81" {
		t.Errorf("first = %s", got)
	}
	if got := g["kinds"].String(); got != `("list", "dict", 2, True)` {
		t.Errorf("kinds = %s", got)
	}
	if got := g["joined"].Type(); got != "list" {
		t.Errorf("joined type = %s", got)
	}
	if got := g["keys"].String(); got != `["a", "c"]` {
		t.Errorf("keys = %s", got)
	}
}

func TestObjectBehavior(t *testing.T) {
	g, err := run(t, `
load('@k8s//apps/v1', 'Deployment')
load('@k8s//core/v1', 'Container', 'Service')
c = Container(name = "web", image = "nginx", ports = [{"containerPort": 80}])
d = Deployment(metadata = {"name": "d"}, spec = {"template": {"spec": {"containers": [c]}}})
d.spec.replicas = 3
d.metadata.labels = {"a": "b"}
d.merge({"metadata": {"annotations": {"x": "y"}}})
port = d.spec.template.spec.containers[0].ports[0].containerPort
unset = d.spec.paused
kind = d.kind
api = d.apiVersion
has = "spec" in d
same = Service(metadata = {"name": "s"}) == Service(metadata = {"name": "s"})
cp = d.copy()
cp.spec.replicas = 9
orig = d.spec.replicas
got = c.get("image")
dflt = c.get("command", "none")
plain = Container(name = "x").to_dict()
`)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"port": "80", "unset": "None", "kind": `"Deployment"`, "api": `"apps/v1"`, "has": "True",
		"same": "True", "orig": "3", "got": `"nginx"`, "dflt": `"none"`, "plain": `{"name": "x"}`,
	} {
		if s := g[name].String(); s != want {
			t.Errorf("%s = %s, want %s", name, s, want)
		}
	}
	p, err := typed.ToPlain(g["d"])
	if err != nil {
		t.Fatal(err)
	}
	md := p.(map[string]any)["metadata"].(map[string]any)
	if md["annotations"].(map[string]any)["x"] != "y" || md["labels"].(map[string]any)["a"] != "b" {
		t.Errorf("metadata = %v", md)
	}
}

func TestAssignmentChecks(t *testing.T) {
	for src, want := range map[string]string{
		"d.spec.replicas = 'three'": "replicas: want int, got string",
		"d.spec.replicaz = 3":       `unknown field "replicaz"`,
		"x = d.spec.replicaz":       `unknown field "replicaz"`,
	} {
		_, err := run(t, "load('@k8s//apps/v1', 'Deployment')\nd = Deployment(spec = {})\n"+src+"\n")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", src, err, want)
		}
	}
	// Frozen objects (module globals after load) reject mutation.
	g, err := run(t, "load('@k8s//apps/v1', 'Deployment')\nd = Deployment(spec = {})\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := g["d"].(starlark.HasSetField).SetField("spec", starlark.None); err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Errorf("SetField on frozen object: %v", err)
	}
}

func TestModuleHint(t *testing.T) {
	mods := []string{"apps/v1", "core/v1", "networking.k8s.io/v1", "rbac.authorization.k8s.io/v1"}
	for path, want := range map[string]string{
		"networking/v1": `"networking.k8s.io/v1"`,
		"rbac/v1":       `"rbac.authorization.k8s.io/v1"`,
		"app/v1":        `"apps/v1"`,
	} {
		if got := typed.ModuleHint(path, mods); !strings.Contains(got, want) {
			t.Errorf("%s: hint %q, want %s", path, got, want)
		}
	}
}

// Typed objects own their contents: assignment copies, so one object
// reused in two places can't make them change together.
func TestCopyOnAssignment(t *testing.T) {
	g, err := run(t, `
load("@k8s//core/v1", "Container", "PodSpec")
load("@k8s//meta/v1", "ManagedFieldsEntry")
c = Container(name = "web", image = "web:1")
a = PodSpec(containers = [c])
b = PodSpec(containers = [c])
b.containers[0].image = "web:2"   # through the path: changes b only
c.image = "web:3"                 # the original: changes neither
b.containers.append(c)
c.name = "late"                   # after append: no effect
sc = {"runAsUser": 1}
a.containers[0].securityContext = sc
sc["runAsUser"] = 2
raw = {"f:x": {}}
m = ManagedFieldsEntry(fieldsV1 = raw)  # a free-form field
raw["f:y"] = {}
r = [
    a.containers[0].image,
    [x.image for x in b.containers],
    [x.name for x in b.containers],
    a.containers[0].securityContext.runAsUser,
    sorted(m.fieldsV1.keys()),
]
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := g["r"].String(); got != `["web:1", ["web:2", "web:3"], ["web", "web"], 1, ["f:x"]]` {
		t.Errorf("got %s", got)
	}
}
