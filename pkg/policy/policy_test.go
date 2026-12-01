package policy

import (
	"encoding/base64"
	"strings"
	"testing"
)

func obj(i int, ref string, d map[string]any) Object { return Object{Data: d, Ref: ref, Index: i} }

func deployment(ns string, podSpec, selector, labels map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": ns},
		"spec": map[string]any{
			"selector": map[string]any{"matchLabels": selector},
			"template": map[string]any{"metadata": map[string]any{"labels": labels}, "spec": podSpec},
		},
	}
}

func TestRules(t *testing.T) {
	good := map[string]any{"containers": []any{map[string]any{
		"name": "web", "image": "ghcr.io/acme/web:1.2", "readinessProbe": map[string]any{},
		"resources": map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "64Mi"}, "limits": map[string]any{"memory": "64Mi"}},
	}}}
	bad := map[string]any{
		"hostNetwork": true,
		"volumes":     []any{map[string]any{"name": "h", "hostPath": map[string]any{"path": "/"}}},
		"containers": []any{
			map[string]any{"name": "a", "image": "nginx", "securityContext": map[string]any{"privileged": true}},
			map[string]any{"name": "b", "image": "localhost:5000/x:latest", "resources": map[string]any{"limits": map[string]any{"memory": "1Gi"}}},
			map[string]any{"name": "c", "image": "x@sha256:abc"},
		},
	}
	sel := map[string]any{"app": "web"}
	secret := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "s", "namespace": "prod"},
		"data": map[string]any{"pw": base64.StdEncoding.EncodeToString([]byte("hunter22"))}}
	cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c", "namespace": "prod"},
		"data": map[string]any{"dsn": "u:hunter22@db"}}
	objs := []Object{
		obj(0, "apps/Deployment prod/web", deployment("prod", good, sel, sel)),
		obj(1, "apps/Deployment other/web", deployment("other", bad, sel, map[string]any{"app": "x"})),
		obj(2, "Secret prod/s", secret),
		obj(3, "ConfigMap prod/c", cm),
	}
	vs := Check(objs, Input{ReleaseNamespace: "prod", Sensitive: []string{"hunter22"}})
	var got []string
	for _, v := range vs {
		got = append(got, string(v.Level)+" "+v.String())
	}
	want := []string{
		"warn PIRI001 apps/Deployment other/web: containers[0] (a): image \"nginx\" has no tag; pin a version or digest",
		"warn PIRI001 apps/Deployment other/web: containers[1] (b): image \"localhost:5000/x:latest\" uses the latest tag; pin a version or digest",
		"warn PIRI002 apps/Deployment other/web: containers[0] (a): no memory limit, CPU request, memory request",
		"warn PIRI002 apps/Deployment other/web: containers[1] (b): no CPU request",
		"warn PIRI002 apps/Deployment other/web: containers[2] (c): no memory limit, CPU request, memory request",
		"warn PIRI003 apps/Deployment other/web: containers[0] (a): privileged container",
		"warn PIRI003 apps/Deployment other/web: spec.template.spec.hostNetwork is true",
		"warn PIRI003 apps/Deployment other/web: spec.template.spec.volumes[0] (h) is a hostPath volume",
		"warn PIRI004 apps/Deployment other/web: containers[0] (a) has no readinessProbe",
		"warn PIRI004 apps/Deployment other/web: containers[1] (b) has no readinessProbe",
		"warn PIRI004 apps/Deployment other/web: containers[2] (c) has no readinessProbe",
		"warn PIRI006 apps/Deployment other/web: spec.selector.matchLabels app=web not in spec.template.metadata.labels",
		"error PIRI007 apps/Deployment other/web: namespace \"other\" is not the release namespace \"prod\"; set spec.multiNamespace: true in piri.yaml if the package needs it",
		"error PIRI005 ConfigMap prod/c: contains a sensitive value that is also stored in Secret prod/s; keep it only in the Secret",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each finding names the part it is about, so callers can point at it.
	paths := map[string]bool{}
	for _, v := range vs {
		paths[v.Rule+" "+v.Path] = true
	}
	for _, p := range []string{
		"PIRI002 spec.template.spec.containers[1]",
		"PIRI003 spec.template.spec.containers[0].securityContext",
		"PIRI003 spec.template.spec.hostNetwork",
		"PIRI003 spec.template.spec.volumes[0]",
		"PIRI004 spec.template.spec.containers[2]",
		"PIRI006 spec.selector",
		"PIRI007 metadata.namespace",
		"PIRI005 ",
	} {
		if !paths[p] {
			t.Errorf("no violation %q in %v", p, paths)
		}
	}

	// Levels are configurable; multiNamespace allows other namespaces.
	cfg := &Config{Rules: map[string]Level{"PIRI001": Error, "PIRI002": Off, "PIRI003": Off, "PIRI004": Off, "PIRI006": Off, "PIRI005": Off}}
	vs = Check(objs, Input{ReleaseNamespace: "prod", MultiNamespace: true, Config: cfg})
	if len(vs) != 2 || vs[0].Level != Error || vs[0].Rule != "PIRI001" {
		t.Errorf("configured: %v", vs)
	}
	if err := (&Config{Rules: map[string]Level{"PIRI999": Warn}}).Validate(); err == nil {
		t.Error("unknown rule should be an error")
	}
}

func TestParseFile(t *testing.T) {
	cfg, err := Parse([]byte("apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI001: error\n  PIRI004: off\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.level("PIRI001") != Error || cfg.level("PIRI004") != Off || cfg.level("PIRI007") != Error {
		t.Errorf("levels: %v", cfg.Rules)
	}
	for src, want := range map[string]string{
		"apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI999: warn\n":       "unknown rule",
		"apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  PIRI001: loud\n":       "level must be",
		"apiVersion: piri.dev/v1alpha1\nkind: Policy\nrulez: {}\n":                     "field rulez not found",
		"apiVersion: piri.dev/v1alpha1\nkind: Release\n":                               "kind Policy",
		"apiVersion: piri.dev/v1alpha1\nkind: Policy\nstarlark:\n  - file: org.star\n": "org.star: no such file",
		"apiVersion: piri.dev/v1alpha1\nkind: Policy\nrules:\n  ORG001: warn\n":        "unknown rule",
	} {
		if _, err := Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
}
