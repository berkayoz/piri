package transform

import (
	"reflect"
	"strings"
	"testing"

	"piri.dev/piri/pkg/k8s/kubedata"
	"piri.dev/piri/pkg/k8s/merge"
	"piri.dev/piri/pkg/k8s/types"
)

func obj(apiVersion, kind, ns, name string, labels map[string]any) map[string]any {
	md := map[string]any{"name": name}
	if ns != "" {
		md["namespace"] = ns
	}
	if labels != nil {
		md["labels"] = labels
	}
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}
}

func TestSelectors(t *testing.T) {
	objs := []*Object{
		{Data: obj("apps/v1", "Deployment", "", "web", map[string]any{"tier": "front"}), Phase: "main"},
		{Data: obj("v1", "Service", "", "web", nil), Phase: "main"},
		{Data: obj("v1", "ConfigMap", "other", "web-config", map[string]any{"tier": "back"}), Phase: "main", Source: "redis"},
		{Data: obj("batch/v1", "Job", "", "migrate", nil), Phase: "migrate"},
		{Data: obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "web", nil), Phase: "main"},
	}
	env := Env{Namespace: func(o *Object) string {
		md := o.Data["metadata"].(map[string]any)
		if ns, _ := md["namespace"].(string); ns != "" {
			return ns
		}
		if o.Data["kind"] == "ClusterRole" {
			return ""
		}
		return "prod"
	}}
	for _, tc := range []struct {
		target Target
		want   []int
	}{
		{Target{}, []int{0, 1, 2, 3, 4}},
		{Target{Kind: "Deployment"}, []int{0}},
		{Target{Kind: "*Role"}, []int{4}},
		{Target{Group: "apps"}, []int{0}},
		{Target{Version: "v1", Kind: "Service"}, []int{1}},
		{Target{Name: "web*"}, []int{0, 1, 2, 4}},
		{Target{Namespace: "prod"}, []int{0, 1, 3}}, // defaulted namespace
		{Target{Namespace: "oth*"}, []int{2}},
		{Target{LabelSelector: "tier in (front,back)"}, []int{0, 2}},
		{Target{LabelSelector: "!tier"}, []int{1, 3, 4}},
		{Target{LabelSelector: "tier!=front"}, []int{1, 2, 3, 4}},
		{Target{Phase: "migrate"}, []int{3}},
		{Target{Source: "redis"}, []int{2}},
		{Target{Source: "self", Name: "web"}, []int{0, 1, 4}},
	} {
		sel, err := tc.target.compile()
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for i, o := range objs {
			if sel.match(o, env) {
				got = append(got, i)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.target.String(), got, tc.want)
		}
	}
}

// TestMergePatch: patch.merge uses the kind's merge schema from Env (the
// merge semantics are tested in pkg/k8s/merge).
func TestMergePatch(t *testing.T) {
	b, err := kubedata.Load("1.37")
	if err != nil {
		t.Fatal(err)
	}
	d := obj("apps/v1", "Deployment", "", "web", nil)
	d["spec"] = map[string]any{"replicas": int64(2), "template": map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": "web", "image": "a:1"}, map[string]any{"name": "side", "image": "b:1"}},
	}}}
	cr := obj("example.com/v1", "Gadget", "", "g", nil)
	cr["spec"] = map[string]any{"items": []any{"a", "b"}}
	objs := []*Object{{Data: d}, {Data: cr}}
	patch := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": "side", "image": "b:2"}},
	}}}}
	env := Env{MergeSchema: func(apiVersion, kind string) *merge.Schema {
		if td := b.ForGVK(types.GVK{Group: "apps", Version: "v1", Kind: kind}); apiVersion == "apps/v1" && td != nil {
			return merge.For(b, td)
		}
		return nil
	}}
	out, err := Apply([]Transform{
		{Patch: &Patch{Target: Target{Kind: "Deployment"}, Merge: patch}},
		{Patch: &Patch{Target: Target{Kind: "Gadget"}, Merge: map[string]any{"spec": map[string]any{"items": []any{"c"}}}}},
	}, objs, env)
	if err != nil {
		t.Fatal(err)
	}
	cs := out[0].Data["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
	if len(cs) != 2 || cs[0].(map[string]any)["image"] != "a:1" || cs[1].(map[string]any)["image"] != "b:2" {
		t.Errorf("containers merged by name: %v", cs)
	}
	if r := out[0].Data["spec"].(map[string]any)["replicas"]; r != int64(2) {
		t.Errorf("replicas = %#v, want int64(2)", r)
	}
	if items := out[1].Data["spec"].(map[string]any)["items"]; !reflect.DeepEqual(items, []any{"c"}) {
		t.Errorf("kind without a schema: items = %v, want [c]", items)
	}
	// The result doesn't share values with the patch: later transforms
	// mutating one object can't change another.
	cs[1].(map[string]any)["image"] = "mutated"
	if patch["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] != "b:2" {
		t.Error("the merge result aliases the patch")
	}
}

func TestApplyMetadataAndOptional(t *testing.T) {
	objs := []*Object{{Data: obj("v1", "Service", "", "web", nil)}}
	ts := []Transform{
		{Labels: map[string]string{"team": "a"}, Annotations: map[string]string{"o": "x"}},
		{Drop: &Drop{Target: Target{Kind: "Ingress"}}, Optional: true},
	}
	out, err := Apply(ts, objs, Env{})
	if err != nil {
		t.Fatal(err)
	}
	md := out[0].Data["metadata"].(map[string]any)
	if md["labels"].(map[string]any)["team"] != "a" || md["annotations"].(map[string]any)["o"] != "x" {
		t.Errorf("metadata: %v", md)
	}
	ts[1].Optional = false
	if _, err := Apply(ts, objs, Env{}); err == nil || !strings.Contains(err.Error(), "transforms[1] (drop {kind=Ingress}): target {kind=Ingress} matches no objects") {
		t.Errorf("got %v", err)
	}
	// An empty selector matching nothing (an empty render) is fine.
	if _, err := Apply(ts[:1], nil, Env{}); err != nil {
		t.Error(err)
	}
}

func TestLoadNumbers(t *testing.T) {
	ts, err := Load([]byte("- patch: {target: {kind: Deployment}, merge: {spec: {replicas: 3, ratio: 0.5}}}"), "")
	if err != nil {
		t.Fatal(err)
	}
	spec := ts[0].Patch.Merge["spec"].(map[string]any)
	if spec["replicas"] != int64(3) || spec["ratio"] != 0.5 {
		t.Errorf("numbers: %#v", spec)
	}
}

func TestSourcePaths(t *testing.T) {
	for _, tc := range []struct {
		want, path string
		ok         bool
	}{
		{"self", "", true}, {"self", "redis", false},
		{"redis", "redis", true}, {"redis", "redis/common", true}, {"redis", "redisx", false}, {"redis", "", false},
		{"redis/common", "redis/common", true}, {"redis/common", "redis", false}, {"common", "redis/common", false},
	} {
		if got := sourceMatches(tc.want, tc.path); got != tc.ok {
			t.Errorf("source %q on %q: got %v", tc.want, tc.path, got)
		}
	}
	for _, bad := range []string{"redis/", "/redis", "a//b", "self/x", "redis/self"} {
		if _, err := (&Target{Source: bad}).compile(); err == nil || !strings.Contains(err.Error(), "dependency alias path") {
			t.Errorf("source %q: want an error, got %v", bad, err)
		}
		if err := Validate([]Transform{{Drop: &Drop{Target: Target{Source: bad}}}}); err == nil || !strings.Contains(err.Error(), "target.source") {
			t.Errorf("source %q: want a load-time error, got %v", bad, err)
		}
	}
}
