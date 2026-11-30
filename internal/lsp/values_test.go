package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValuesCompletion(t *testing.T) {
	c := newClient(t, nil)
	webCase := example(t, "webapp/tests/values/new.yaml")
	podCase := example(t, "podinfo/tests/values/new.yaml")
	for _, tc := range []struct {
		name, file, text string
		want, not        []string
	}{
		{"top-level keys", webCase, "rep‸", []string{"replicas", "image", "ingress"}, nil},
		{"nested keys", webCase, "ingress:\n  enabled: true\n  ‸", []string{"host", "className", "tls"}, []string{"enabled", "replicas"}},
		{"enum value", webCase, "image:\n  pullPolicy: ‸", []string{"Always", "IfNotPresent", "Never"}, nil},
		{"bool value", webCase, "ingress:\n  enabled: ‸", []string{"true", "false"}, nil},
		{"k8s keys", webCase, "resources:\n  limits:\n    memory: 1Gi\n  ‸", []string{"requests", "claims"}, []string{"limits"}},
		{"dependency values", podCase, "redis:\n  config:\n    ‸", []string{"maxMemory", "service", "resources"}, nil},
		{"list of k8s items", podCase, "redis:\n  config:\n    tolerations:\n      - ‸", []string{"key", "operator", "effect"}, nil},
		{"list item siblings", podCase, "redis:\n  config:\n    tolerations:\n      - key: a\n        ‸", []string{"operator"}, []string{"key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := c.complete(tc.file, tc.text)
			wantLabels(t, items, tc.want...)
			noLabels(t, items, tc.not...)
		})
	}
}

func TestValuesHoverAndDefinition(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/tests/values/new.yaml")
	h := c.hover(file, "image:\n  t‸ag: v1\n")
	if !strings.Contains(h, "Image tag. Empty means the package appVersion.") || !strings.Contains(h, ".image.tag") {
		t.Errorf("hover:\n%s", h)
	}
	h = c.hover(file, "resources:\n  lim‸its: {}\n")
	if !strings.Contains(h, "Limits describes the maximum amount") {
		t.Errorf("k8s hover:\n%s", h)
	}
	locs := c.definition(file, "image:\n  t‸ag: v1\n")
	schemaSrc := readExample(t, "webapp/schema.star")
	line := strings.Count(schemaSrc[:strings.Index(schemaSrc, "tag = s.string(")], "\n")
	if len(locs) != 1 || !strings.HasSuffix(locs[0].URI, "/webapp/schema.star") || locs[0].Range.Start.Line != line {
		t.Errorf("definition = %+v, want schema.star:%d", locs, line)
	}
	// Through s.dep into the dependency's schema.
	locs = c.definition(example(t, "podinfo/tests/values/new.yaml"), "redis:\n  config:\n    maxM‸emory: 1mb\n")
	if len(locs) != 1 || !strings.HasSuffix(locs[0].URI, "/redis/schema.star") {
		t.Errorf("dependency definition = %+v", locs)
	}
}

func TestValuesDiagnostics(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/tests/values/new.yaml")
	c.open(file, "replicaz: 2\nimage:\n  pullPolicy: Sometimes\n")
	ds := c.diagnostics(file)
	var msgs []string
	for _, d := range ds {
		msgs = append(msgs, d.Message)
	}
	all := strings.Join(msgs, "\n")
	if !strings.Contains(all, `unknown key ".replicaz"`) || !strings.Contains(all, ".image.pullPolicy") {
		t.Fatalf("diagnostics:\n%s", all)
	}
	for _, d := range ds {
		if strings.Contains(d.Message, "replicaz") && d.Range.Start.Line != 0 {
			t.Errorf("replicaz at line %d", d.Range.Start.Line)
		}
		if strings.Contains(d.Message, "pullPolicy") && d.Range.Start.Line != 2 {
			t.Errorf("pullPolicy at line %d", d.Range.Start.Line)
		}
	}
	// A test case that expects an error isn't checked.
	c.open(file, "# piri:test expect-error=\"x\"\nreplicaz: 2\n")
	if ds := c.diagnostics(file); len(ds) != 0 {
		t.Errorf("expect-error case has diagnostics: %+v", ds)
	}
}

func TestReleaseFile(t *testing.T) {
	dir := t.TempDir()
	rel, _ := filepath.Rel(dir, example(t, "webapp"))
	release := "apiVersion: piri.dev/v1alpha1\nkind: Release\nmetadata:\n  name: shop\nspec:\n  package: " + filepath.ToSlash(rel) + "\n  valuesFiles: [values/prod.yaml]\n  values:\n    "
	if err := os.MkdirAll(filepath.Join(dir, "values"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release.yaml"), []byte(release+"replicas: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, nil)
	wantLabels(t, c.complete(filepath.Join(dir, "release.yaml"), release+"rep‸"), "replicas")
	// A values file the Release file lists.
	prod := filepath.Join(dir, "values", "prod.yaml")
	wantLabels(t, c.complete(prod, "ingress:\n  ‸"), "host")
	c.open(prod, "ingress:\n  hots: x\n")
	ds := c.diagnostics(prod)
	if len(ds) != 1 || !strings.Contains(ds[0].Message, "unknown key") {
		t.Errorf("diagnostics: %+v", ds)
	}
}
