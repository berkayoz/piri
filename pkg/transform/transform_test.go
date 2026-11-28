package transform

import (
	"reflect"
	"strings"
	"testing"

	"piri.dev/piri/pkg/k8s/kubedata"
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

func TestStrategicMerge(t *testing.T) {
	b, err := kubedata.Load("1.37")
	if err != nil {
		t.Fatal(err)
	}
	deploy := types.PatchMeta(b, b.ForGVK(types.GVK{Group: "apps", Version: "v1", Kind: "Deployment"}), false)
	d := obj("apps/v1", "Deployment", "", "web", nil)
	d["spec"] = map[string]any{"replicas": int64(2), "template": map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": "web", "image": "a:1"}, map[string]any{"name": "side", "image": "b:1"}},
	}}}
	out, err := strategicMerge(d, map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": "side", "image": "b:2"}},
	}}}}, deploy)
	if err != nil {
		t.Fatal(err)
	}
	cs := out["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
	if len(cs) != 2 || cs[1].(map[string]any)["image"] != "b:2" || cs[0].(map[string]any)["image"] != "a:1" {
		t.Errorf("containers merged by name: %v", cs)
	}
	if r := out["spec"].(map[string]any)["replicas"]; r != int64(2) {
		t.Errorf("replicas = %#v, want int64(2)", r)
	}
	// retainKeys (with the directive kubectl apply would send) drops
	// rollingUpdate when switching to Recreate.
	d["spec"].(map[string]any)["strategy"] = map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": int64(1)}}
	out, err = strategicMerge(d, map[string]any{"spec": map[string]any{"strategy": map[string]any{"type": "Recreate", "$retainKeys": []any{"type"}}}}, deploy)
	if err != nil {
		t.Fatal(err)
	}
	if st := out["spec"].(map[string]any)["strategy"]; !reflect.DeepEqual(st, map[string]any{"type": "Recreate"}) {
		t.Errorf("retainKeys strategy: %v", st)
	}

	// Custom resources with a schema: list-type map lists merge by key.
	crd := &types.TypeDef{Name: "Widget", Fields: map[string]*types.Field{
		"spec": {Kind: types.KindObject, Obj: &types.TypeDef{Fields: map[string]*types.Field{
			"ports": {Kind: types.KindArray, ListType: "map", ListMapKeys: []string{"name"}, Items: &types.Field{Kind: types.KindObject, Obj: &types.TypeDef{Fields: map[string]*types.Field{
				"name": {Kind: types.KindString}, "port": {Kind: types.KindInteger},
			}}}},
			"items": {Kind: types.KindArray, Items: &types.Field{Kind: types.KindString}},
			"extra": {Kind: types.KindObject, Obj: &types.TypeDef{Open: true}},
		}}},
	}}
	cr := obj("example.com/v1", "Widget", "", "w", nil)
	cr["spec"] = map[string]any{"ports": []any{map[string]any{"name": "a", "port": int64(1)}, map[string]any{"name": "b", "port": int64(2)}}, "items": []any{"x", "y"}, "extra": map[string]any{"k": map[string]any{"z": true}}}
	out, err = strategicMerge(cr, map[string]any{"spec": map[string]any{
		"ports": []any{map[string]any{"name": "b", "port": int64(3)}},
		"items": []any{"z"},
		"extra": map[string]any{"k": map[string]any{"q": 1}},
	}}, types.PatchMeta(nil, crd, true))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"ports": []any{map[string]any{"name": "a", "port": int64(1)}, map[string]any{"name": "b", "port": int64(3)}},
		"items": []any{"z"},
		"extra": map[string]any{"k": map[string]any{"z": true, "q": int64(1)}},
	}
	if !reflect.DeepEqual(out["spec"], want) {
		t.Errorf("CR merge:\n got %v\nwant %v", out["spec"], want)
	}

	// Kinds without known types: JSON merge patch, lists are replaced.
	cr = obj("example.com/v1", "Gadget", "", "g", nil)
	cr["spec"] = map[string]any{"items": []any{"a", "b"}, "keep": true}
	out, err = strategicMerge(cr, map[string]any{"spec": map[string]any{"items": []any{"c"}, "size": 1.5}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"items": []any{"c"}, "keep": true, "size": 1.5}; !reflect.DeepEqual(out["spec"], want) {
		t.Errorf("untyped merge: got %v, want %v", out["spec"], want)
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
