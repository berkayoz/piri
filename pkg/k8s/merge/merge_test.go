package merge_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/merge"
	"piri.dev/piri/pkg/k8s/types"
)

func builtin(t *testing.T, group, version, kind string) *merge.Schema {
	t.Helper()
	b, err := kubedata.Load("1.37")
	if err != nil {
		t.Fatal(err)
	}
	td := b.ForGVK(types.GVK{Group: group, Version: version, Kind: kind})
	if td == nil {
		t.Fatalf("no type %s/%s %s", group, version, kind)
	}
	return merge.For(b, td)
}

// js decodes JSON with integers as int64, as rendered objects have them.
func js(t *testing.T, s string) map[string]any {
	t.Helper()
	var v any
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return fixNumbers(v).(map[string]any)
}

func fixNumbers(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			v[k] = fixNumbers(e)
		}
	case []any:
		for i, e := range v {
			v[i] = fixNumbers(e)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
		f, _ := v.Float64()
		return f
	}
	return v
}

func check(t *testing.T, name string, s *merge.Schema, obj, patch, want string) {
	t.Helper()
	o, p := js(t, obj), js(t, patch)
	before, _ := json.Marshal(o)
	got, err := merge.Apply(o, p, s)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	if after, _ := json.Marshal(o); string(after) != string(before) {
		t.Errorf("%s: Apply modified the object", name)
	}
	if w := js(t, want); !reflect.DeepEqual(got, w) {
		g, _ := json.Marshal(got)
		e, _ := json.Marshal(w)
		t.Errorf("%s:\n got %s\nwant %s", name, g, e)
	}
}

const deploy = `{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web"}, "spec": {
  "replicas": 2,
  "selector": {"matchLabels": {"app": "web"}},
  "template": {"spec": {
    "nodeSelector": {"disk": "ssd"},
    "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "a:1", "ports": [{"containerPort": 80}], "env": [{"name": "A", "value": "1"}, {"name": "B", "value": "2"}]},
      {"name": "side", "image": "b:1"}
    ]}}}}`

func TestBuiltinKinds(t *testing.T) {
	s := builtin(t, "apps", "v1", "Deployment")
	check(t, "containers merge by name", s, deploy,
		`{"spec": {"template": {"spec": {"containers": [{"name": "side", "image": "b:2"}, {"name": "new", "image": "c:1"}]}}}}`,
		`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web"}, "spec": {
  "replicas": 2,
  "selector": {"matchLabels": {"app": "web"}},
  "template": {"spec": {
    "nodeSelector": {"disk": "ssd"},
    "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "a:1", "ports": [{"containerPort": 80}], "env": [{"name": "A", "value": "1"}, {"name": "B", "value": "2"}]},
      {"name": "side", "image": "b:2"},
      {"name": "new", "image": "c:1"}
    ]}}}}`)

	// Ports are keyed by containerPort and protocol; the missing protocol
	// defaults to TCP, so this UDP port is a second entry, and a TCP port
	// 80 the same entry. Merged lists follow the patch's order (as with
	// server-side apply), keeping the object's other elements around it.
	check(t, "ports by both keys, with the protocol default", s, deploy,
		`{"spec": {"template": {"spec": {"containers": [{"name": "web", "ports": [{"containerPort": 80, "protocol": "UDP"}, {"containerPort": 80, "protocol": "TCP", "name": "http"}]}]}}}}`,
		`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web"}, "spec": {
  "replicas": 2,
  "selector": {"matchLabels": {"app": "web"}},
  "template": {"spec": {
    "nodeSelector": {"disk": "ssd"},
    "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "a:1", "ports": [{"containerPort": 80, "protocol": "UDP"}, {"containerPort": 80, "protocol": "TCP", "name": "http"}], "env": [{"name": "A", "value": "1"}, {"name": "B", "value": "2"}]},
      {"name": "side", "image": "b:1"}
    ]}}}}`)

	check(t, "atomic map, atomic struct and atomic list are replaced", s, deploy,
		`{"spec": {"selector": {"matchExpressions": [{"key": "app", "operator": "Exists"}]}, "template": {"spec": {"nodeSelector": {"pool": "web"}, "tolerations": [{"key": "b", "operator": "Exists"}]}}}}`,
		`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web"}, "spec": {
  "replicas": 2,
  "selector": {"matchExpressions": [{"key": "app", "operator": "Exists"}]},
  "template": {"spec": {
    "nodeSelector": {"pool": "web"},
    "tolerations": [{"key": "b", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "a:1", "ports": [{"containerPort": 80}], "env": [{"name": "A", "value": "1"}, {"name": "B", "value": "2"}]},
      {"name": "side", "image": "b:1"}
    ]}}}}`)

	check(t, "null deletes; $patch: delete removes a keyed element", s, deploy,
		`{"spec": {"replicas": null, "template": {"spec": {"nodeSelector": {"disk": null}, "containers": [{"name": "side", "$patch": "delete"}, {"name": "web", "env": [{"name": "A", "$patch": "delete"}]}]}}}}`,
		`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web"}, "spec": {
  "selector": {"matchLabels": {"app": "web"}},
  "template": {"spec": {
    "nodeSelector": {},
    "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "a:1", "ports": [{"containerPort": 80}], "env": [{"name": "B", "value": "2"}]}
    ]}}}}`)

	check(t, "$patch: replace on a list and an object", s, deploy,
		`{"spec": {"template": {"spec": {"containers": [{"$patch": "replace"}, {"name": "only", "image": "z:1"}]}}, "selector": {"$patch": "replace", "matchLabels": {"x": "y"}}}}`,
		`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web"}, "spec": {
  "replicas": 2,
  "selector": {"matchLabels": {"x": "y"}},
  "template": {"spec": {
    "nodeSelector": {"disk": "ssd"},
    "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [{"name": "only", "image": "z:1"}]}}}}`)

	check(t, "labels merge; unknown fields merge as free-form values", s, deploy,
		`{"metadata": {"labels": {"team": "a"}}, "spec": {"template": {"spec": {"futureField": {"x": 1}}}}}`,
		`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "web", "labels": {"team": "a"}}, "spec": {
  "replicas": 2,
  "selector": {"matchLabels": {"app": "web"}},
  "template": {"spec": {
    "futureField": {"x": 1},
    "nodeSelector": {"disk": "ssd"},
    "tolerations": [{"key": "a", "operator": "Exists"}],
    "containers": [
      {"name": "web", "image": "a:1", "ports": [{"containerPort": 80}], "env": [{"name": "A", "value": "1"}, {"name": "B", "value": "2"}]},
      {"name": "side", "image": "b:1"}
    ]}}}}`)
}

func TestErrors(t *testing.T) {
	s := builtin(t, "apps", "v1", "Deployment")
	for _, tc := range []struct{ patch, want string }{
		{`{"spec": {"strategy": {"$retainKeys": ["type"], "type": "Recreate"}}}`, "$retainKeys isn't supported"},
		{`{"spec": {"template": {"spec": {"$setElementOrder/containers": [{"name": "web"}]}}}}`, "$setElementOrder/containers isn't supported"},
		{`{"spec": {"template": {"spec": {"tolerations": [{"key": "a", "$patch": "delete"}]}}}}`, "spec.template.spec.tolerations: $patch: delete needs a list with keys"},
		{`{"spec": {"selector": {"$patch": "merge"}}}`, "unknown $patch merge"},
	} {
		_, err := merge.Apply(js(t, deploy), js(t, tc.patch), s)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want an error containing %q, got %v", tc.patch, tc.want, err)
		}
	}
}

const widgetCRD = `{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
 "metadata": {"name": "widgets.example.com"},
 "spec": {"group": "example.com", "names": {"kind": "Widget", "plural": "widgets"}, "scope": "Namespaced",
  "versions": [{"name": "v1", "served": true, "storage": true, "schema": {"openAPIV3Schema": {"type": "object", "properties": {
    "spec": {"type": "object", "properties": {
      "routes": {"type": "array", "x-kubernetes-list-type": "map", "x-kubernetes-list-map-keys": ["host", "port"],
        "items": {"type": "object", "required": ["host"], "properties": {"host": {"type": "string"}, "port": {"type": "integer", "default": 80}, "to": {"type": "string"}}}},
      "tags": {"type": "array", "x-kubernetes-list-type": "set", "items": {"type": "string"}},
      "order": {"type": "array", "items": {"type": "string"}},
      "selector": {"type": "object", "x-kubernetes-map-type": "atomic", "additionalProperties": {"type": "string"}},
      "extra": {"type": "object", "x-kubernetes-preserve-unknown-fields": true}
    }}}}}}]}}`

func TestCRD(t *testing.T) {
	c, err := crd.Parse(js(t, widgetCRD))
	if err != nil {
		t.Fatal(err)
	}
	s := merge.For(nil, c.TypeDef(c.Versions[0]))
	obj := `{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "w"}, "spec": {
  "routes": [{"host": "a", "to": "x"}, {"host": "a", "port": 8080, "to": "y"}],
  "tags": ["one", "two"], "order": ["1", "2"], "selector": {"k": "v"}, "extra": {"deep": {"a": 1}, "list": [1, 2]}}}`
	// The route without a port is keyed with the port's default (80).
	if _, err := merge.Apply(js(t, obj), js(t, `{"spec": {"routes": [{"to": "q"}]}}`), s); err == nil || !strings.Contains(err.Error(), `spec.routes: an element needs the list's key "host"`) {
		t.Errorf("want a missing key error, got %v", err)
	}
	check(t, "CRD list map by both keys, set union, atomic list and map, free-form", s, obj,
		`{"spec": {"routes": [{"host": "a", "to": "z"}, {"host": "b"}], "tags": ["three", "one"], "order": ["3"], "selector": {"n": "m"}, "extra": {"deep": {"b": 2}, "list": [3]}}}`,
		`{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "w"}, "spec": {
  "routes": [{"host": "a", "to": "z"}, {"host": "a", "port": 8080, "to": "y"}, {"host": "b"}],
  "tags": ["three", "one", "two"], "order": ["3"], "selector": {"n": "m"}, "extra": {"deep": {"a": 1, "b": 2}, "list": [3]}}}`)
}

func TestDeduced(t *testing.T) {
	check(t, "kinds without a schema: maps merge, lists are replaced", nil,
		`{"apiVersion": "x.example.com/v1", "kind": "Gadget", "spec": {"items": ["a", "b"], "keep": true, "m": {"a": 1}}}`,
		`{"spec": {"items": ["c"], "size": 1.5, "m": {"b": 2, "a": null}}}`,
		`{"apiVersion": "x.example.com/v1", "kind": "Gadget", "spec": {"items": ["c"], "keep": true, "size": 1.5, "m": {"b": 2}}}`)
}
