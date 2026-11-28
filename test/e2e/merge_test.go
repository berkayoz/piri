//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/merge"
	"piri.dev/piri/pkg/k8s/types"
)

// TestMergeMatchesServerSideApply: a release transform's merge patch gives
// the same object as server-side applying the patch, with a second field
// manager, on top of the object. For each case, object A is the server's
// result (apply the object, then the patch) and object B is piri's merge
// applied as a whole; their stored specs must be equal. It covers the
// cluster's minor with piri's bundle for it, and a CRD.
func TestMergeMatchesServerSideApply(t *testing.T) {
	ns := namespace(t, "merge")
	kubectl(t, "create", "ns", ns)
	var ver struct{ Minor string }
	if err := json.Unmarshal([]byte(kubectl(t, "get", "--raw", "/version")), &ver); err != nil {
		t.Fatal(err)
	}
	minor := "1." + strings.TrimSuffix(ver.Minor, "+")
	b, err := kubedata.Load(minor)
	if err != nil {
		t.Fatal(err)
	}
	builtin := func(group, version, kind string) *merge.Schema {
		td := b.ForGVK(types.GVK{Group: group, Version: version, Kind: kind})
		if td == nil {
			t.Fatalf("no %s type in the %s bundle", kind, minor)
		}
		return merge.For(b, td)
	}

	kubectlIn(t, mergeCRD, "apply", "--server-side", "-f", "-")
	t.Cleanup(func() { exec.Command("kubectl", "delete", "crd", "mergetests.e2e.piri.dev", "--wait=false").Run() })
	kubectl(t, "wait", "--for=condition=Established", "crd/mergetests.e2e.piri.dev", "--timeout=60s")
	c, err := crd.Parse(decode(t, mergeCRD))
	if err != nil {
		t.Fatal(err)
	}
	crdSchema := merge.For(nil, c.TypeDef(c.Versions[0]))

	for _, tc := range []struct {
		name, resource string
		schema         *merge.Schema
		obj, patch     string
	}{
		{"deployment", "deployment", builtin("apps", "v1", "Deployment"), `{"apiVersion": "apps/v1", "kind": "Deployment", "spec": {
  "replicas": 1, "selector": {"matchLabels": {"app": "m"}},
  "template": {"metadata": {"labels": {"app": "m"}}, "spec": {
    "nodeSelector": {"disk": "ssd"}, "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "registry.k8s.io/pause:3.10", "ports": [{"containerPort": 80}], "env": [{"name": "A", "value": "1"}, {"name": "B", "value": "2"}]},
      {"name": "side", "image": "registry.k8s.io/pause:3.10"}]}}}}`,
			`{"metadata": {"labels": {"team": "x"}}, "spec": {"template": {"metadata": {"labels": {"tier": "web"}}, "spec": {
  "nodeSelector": {"pool": "web"}, "tolerations": [{"key": "b", "operator": "Exists"}],
  "containers": [
    {"name": "side", "env": [{"name": "C", "value": "3"}]},
    {"name": "web", "ports": [{"containerPort": 80, "protocol": "UDP"}, {"containerPort": 80, "name": "http"}], "env": [{"name": "B", "value": "two"}]},
    {"name": "new", "image": "registry.k8s.io/pause:3.10"}]}}}}`},
		{"service", "service", builtin("", "v1", "Service"), `{"apiVersion": "v1", "kind": "Service", "spec": {
  "selector": {"app": "m"}, "ports": [{"name": "http", "port": 80, "targetPort": 8080}]}}`,
			`{"spec": {"selector": {"other": "x"}, "ports": [{"name": "dns", "port": 80, "protocol": "UDP", "targetPort": 53}, {"name": "http", "port": 80, "targetPort": 9090}]}}`},
		{"crd", "mergetests.e2e.piri.dev", crdSchema, `{"apiVersion": "e2e.piri.dev/v1", "kind": "MergeTest", "spec": {
  "routes": [{"host": "a", "to": "x"}, {"host": "a", "port": 8080, "to": "y"}],
  "tags": ["one", "two"], "order": ["1", "2"], "selector": {"k": "v"}, "extra": {"deep": {"a": 1}, "list": [1, 2]}}}`,
			`{"spec": {"routes": [{"host": "b"}, {"host": "a", "to": "z"}], "tags": ["three", "one"], "order": ["3"], "selector": {"n": "m"}, "extra": {"deep": {"b": 2}, "list": [3]}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj, patch := decode(t, tc.obj), decode(t, tc.patch)
			merged, err := merge.Apply(obj, patch, tc.schema)
			if err != nil {
				t.Fatal(err)
			}
			a, bName := "merge-"+tc.name+"-ssa", "merge-"+tc.name+"-piri"
			apply := func(name, manager string, v map[string]any, extra ...string) {
				v = withName(v, obj, name, ns)
				kubectlIn(t, encode(t, v), append([]string{"apply", "--server-side", "--field-manager=" + manager, "-f", "-"}, extra...)...)
			}
			apply(a, "base", obj)
			apply(a, "transform", patch, "--force-conflicts")
			apply(bName, "base", merged)
			got := func(name string) map[string]any {
				return comparable(decode(t, kubectl(t, "-n", ns, "get", tc.resource, name, "-o", "json")))
			}
			if ga, gb := got(a), got(bName); !reflect.DeepEqual(ga, gb) {
				t.Errorf("server-side apply and piri's merge differ:\nserver: %s\n  piri: %s\npatch: %s", encode(t, ga), encode(t, gb), tc.patch)
			}
		})
	}
}

const mergeCRD = `{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
 "metadata": {"name": "mergetests.e2e.piri.dev"},
 "spec": {"group": "e2e.piri.dev", "names": {"kind": "MergeTest", "plural": "mergetests"}, "scope": "Namespaced",
  "versions": [{"name": "v1", "served": true, "storage": true, "schema": {"openAPIV3Schema": {"type": "object", "properties": {
    "spec": {"type": "object", "properties": {
      "routes": {"type": "array", "x-kubernetes-list-type": "map", "x-kubernetes-list-map-keys": ["host", "port"],
        "items": {"type": "object", "required": ["host"], "properties": {"host": {"type": "string"}, "port": {"type": "integer", "default": 80}, "to": {"type": "string"}}}},
      "tags": {"type": "array", "x-kubernetes-list-type": "set", "items": {"type": "string"}},
      "order": {"type": "array", "items": {"type": "string"}},
      "selector": {"type": "object", "x-kubernetes-map-type": "atomic", "additionalProperties": {"type": "string"}},
      "extra": {"type": "object", "x-kubernetes-preserve-unknown-fields": true}
    }}}}}}]}}`

// withName returns v as an apply configuration of the object's kind with
// a name and namespace.
func withName(v, obj map[string]any, name, ns string) map[string]any {
	out := map[string]any{}
	for k, e := range v {
		out[k] = e
	}
	out["apiVersion"], out["kind"] = obj["apiVersion"], obj["kind"]
	md := map[string]any{}
	if m, ok := v["metadata"].(map[string]any); ok {
		for k, e := range m {
			md[k] = e
		}
	}
	md["name"], md["namespace"] = name, ns
	out["metadata"] = md
	return out
}

// comparable keeps what the merge decides: spec, labels and annotations,
// without values the server allocates or controllers write.
func comparable(o map[string]any) map[string]any {
	md, _ := o["metadata"].(map[string]any)
	spec, _ := o["spec"].(map[string]any)
	for _, k := range []string{"clusterIP", "clusterIPs"} {
		delete(spec, k)
	}
	if an, ok := md["annotations"].(map[string]any); ok {
		delete(an, "deployment.kubernetes.io/revision") // the controller's, counts updates
	}
	return map[string]any{"labels": md["labels"], "annotations": md["annotations"], "spec": spec}
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return v
}

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(fmt.Errorf("encoding: %w", err))
	}
	return string(b)
}
