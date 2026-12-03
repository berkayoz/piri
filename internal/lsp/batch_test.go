package lsp

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// applyEdits applies LSP edits (UTF-16 positions) to src.
func applyEdits(src string, edits []textEdit) string {
	t := newText(src, false)
	sort.SliceStable(edits, func(i, j int) bool { return t.offset(edits[i].Range.Start) > t.offset(edits[j].Range.Start) })
	for _, e := range edits {
		start, end := t.offset(e.Range.Start), t.offset(e.Range.End)
		src = src[:start] + e.NewText + src[end:]
	}
	return src
}

func (c *client) docRequest(method, path string, extra map[string]any, result any) {
	c.t.Helper()
	params := map[string]any{"textDocument": map[string]any{"uri": pathToURI(path)}}
	for k, v := range extra {
		params[k] = v
	}
	c.call(method, params, result)
}

func TestFormatting(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/lib/new.star")
	src := "def f( ctx ):\n  x={'a':1}\n  return x\n"
	c.open(file, src)
	var edits []textEdit
	c.docRequest("textDocument/formatting", file, map[string]any{"options": map[string]any{"tabSize": 4}}, &edits)
	if got, want := applyEdits(src, edits), "def f(ctx):\n    x = {\"a\": 1}\n    return x\n"; got != want {
		t.Errorf("formatted:\n%s\nwant:\n%s", got, want)
	}
	// A file that doesn't parse is left alone.
	c.open(file, "def f(:\n")
	c.docRequest("textDocument/formatting", file, nil, &edits)
	if len(edits) != 0 {
		t.Errorf("edits for a broken file: %+v", edits)
	}
}

func TestSignatureHelp(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	for _, tc := range []struct {
		name, text, label, active string
	}{
		{"constructor kwarg", "load(\"@k8s//core/v1\", \"Container\")\nx = Container(name = \"x\", ima‸", "Container(", "image"},
		{"constructor value", "load(\"@k8s//core/v1\", \"Container\")\nx = Container(image = \"x‸\")", "Container(", "image"},
		{"std positional", "load(\"@std//names\", \"fullname\")\ndef f(ctx):\n    return fullname(ctx, ‸)", "def fullname(ctx: Ctx, suffix: str | None = None) -> str", "suffix"},
		{"phase kwarg", "load(\"@std//lifecycle\", \"phase\")\nx = phase(\"m\", [], ord‸", "phase(name: str, objects: Collection[Any], order: int = ...", "order"},
		{"schema dsl", "load(\"@std//schema\", \"s\")\nx = s.string(doc = \"a\", ‸)", "s.string(", ""},
		{"nested call", "load(\"@std//names\", \"fullname\")\ndef f(ctx):\n    return fullname(ctx, suffix = str(‸))", "str(", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pos := c.open(web, tc.text)
			var h *signatureHelp
			c.docRequest("textDocument/signatureHelp", web, map[string]any{"position": pos}, &h)
			if h == nil || len(h.Signatures) != 1 {
				t.Fatalf("signature help = %+v", h)
			}
			sig := h.Signatures[0]
			if !strings.HasPrefix(sig.Label, tc.label) {
				t.Errorf("label = %q", sig.Label)
			}
			got := ""
			if h.ActiveParameter < len(sig.Parameters) {
				r := sig.Parameters[h.ActiveParameter].Label
				got = sig.Label[r[0]:r[1]]
			}
			if got != tc.active {
				t.Errorf("active parameter = %q, want %q (label %q)", got, tc.active, sig.Label)
			}
		})
	}
}

func TestAutoImport(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	find := func(items []completionItem, label, detail string) *completionItem {
		for i := range items {
			if items[i].Label == label && strings.Contains(items[i].Detail, detail) {
				return &items[i]
			}
		}
		t.Fatalf("no %s from %s in %v", label, detail, truncateList(labels(items)))
		return nil
	}
	for _, tc := range []struct{ name, text, label, from, want string }{
		{"new load after others", "\"\"\"Doc.\"\"\"\n\nload(\"@k8s//apps/v1\", \"Deployment\")\nload(\"//lib/redis.star\", \"redis\")\n\ndef f(ctx):\n    return Ingr‸",
			"Ingress", "@k8s//networking.k8s.io/v1",
			"\"\"\"Doc.\"\"\"\n\nload(\"@k8s//apps/v1\", \"Deployment\")\nload(\"@k8s//networking.k8s.io/v1\", \"Ingress\")\nload(\"//lib/redis.star\", \"redis\")\n\ndef f(ctx):\n    return Ingr"},
		{"existing load", "load(\"@k8s//apps/v1\", \"Deployment\")\n\ndef f(ctx):\n    return StatefulS‸",
			"StatefulSet", "@k8s//apps/v1",
			"load(\"@k8s//apps/v1\", \"Deployment\", \"StatefulSet\")\n\ndef f(ctx):\n    return StatefulS"},
		{"no loads, docstring", "\"\"\"Doc.\"\"\"\n\ndef f(ctx):\n    return fulln‸",
			"fullname", "@std//names",
			"\"\"\"Doc.\"\"\"\n\nload(\"@std//names\", \"fullname\")\n\ndef f(ctx):\n    return fulln"},
		{"package file", "def f(ctx):\n    return redis_serv‸",
			"redis_service_name", "//lib/redis.star",
			"load(\"//lib/redis.star\", \"redis_service_name\")\n\ndef f(ctx):\n    return redis_serv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := c.complete(web, tc.text)
			it := find(items, tc.label, tc.from)
			src := strings.Replace(tc.text, "‸", "", 1)
			if got := applyEdits(src, it.AdditionalTextEdits); got != tc.want {
				t.Errorf("after the edit:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestCodeActions(t *testing.T) {
	c := newClient(t, nil)
	web := example(t, "webapp/lib/web.star")
	actions := func(path string, diags []diagnostic, only ...string) []codeAction {
		t.Helper()
		var out []codeAction
		ctx := map[string]any{"diagnostics": diags}
		if len(only) > 0 {
			ctx["only"] = only
		}
		c.docRequest("textDocument/codeAction", path, map[string]any{"range": Range{}, "context": ctx}, &out)
		return out
	}
	t.Run("undefined name", func(t *testing.T) {
		src := "def f(ctx):\n    return Ingress()\n"
		c.open(web, src)
		ds := c.diagnostics(web)
		as := actions(web, ds)
		if len(as) == 0 || as[0].Title != `Add load("@k8s//networking.k8s.io/v1", "Ingress")` {
			t.Fatalf("actions = %+v", as)
		}
		if got := applyEdits(src, as[0].Edit.Changes[pathToURI(web)]); !strings.HasPrefix(got, "load(\"@k8s//networking.k8s.io/v1\", \"Ingress\")\n\ndef f") {
			t.Errorf("after the fix:\n%s", got)
		}
	})
	t.Run("did you mean", func(t *testing.T) {
		file := example(t, "webapp/tests/values/new.yaml")
		src := "replicaz: 2\n"
		c.open(file, src)
		as := actions(file, c.diagnostics(file))
		if len(as) != 1 || as[0].Title != "Change to replicas" {
			t.Fatalf("actions = %+v", as)
		}
		if got := applyEdits(src, as[0].Edit.Changes[pathToURI(file)]); got != "replicas: 2\n" {
			t.Errorf("after the fix: %q", got)
		}
	})
	t.Run("organize loads", func(t *testing.T) {
		src := "load(\"//lib/redis.star\", \"redis\")\nload(\"@std//names\", \"fullname\", \"dns_label\")\nload(\"@k8s//core/v1\", \"Service\")\nload(\"@std//names\", \"truncate\")\n\ndef f(ctx):\n    return [Service(), redis(ctx), fullname(ctx), truncate(\"x\")]\n"
		c.open(web, src)
		as := actions(web, nil, "source.organizeImports")
		if len(as) != 1 {
			t.Fatalf("actions = %+v", as)
		}
		want := "load(\"@k8s//core/v1\", \"Service\")\nload(\"@std//names\", \"fullname\", \"truncate\")\nload(\"//lib/redis.star\", \"redis\")\n\ndef f(ctx):\n    return [Service(), redis(ctx), fullname(ctx), truncate(\"x\")]\n"
		if got := applyEdits(src, as[0].Edit.Changes[pathToURI(web)]); got != want {
			t.Errorf("organized:\n%s\nwant:\n%s", got, want)
		}
		// Already organized: no action.
		c.open(web, want)
		if as := actions(web, nil, "source.organizeImports"); len(as) != 0 {
			t.Errorf("actions for organized loads: %+v", as)
		}
	})
}

func TestSymbols(t *testing.T) {
	c := newClient(t, nil)
	sch := example(t, "webapp/schema.star")
	c.openRaw(sch, readExample(t, "webapp/schema.star"))
	var syms []documentSymbol
	c.docRequest("textDocument/documentSymbol", sch, nil, &syms)
	var names []string
	var schema *documentSymbol
	for i, s := range syms {
		names = append(names, s.Name)
		if s.Name == "schema" {
			schema = &syms[i]
		}
	}
	if schema == nil || !strings.Contains(strings.Join(names, ","), "validate") {
		t.Fatalf("symbols = %v", names)
	}
	var image *documentSymbol
	for i, ch := range schema.Children {
		if ch.Name == "image" {
			image = &schema.Children[i]
		}
	}
	if image == nil || len(image.Children) != 3 || image.Children[0].Name != "repository" || image.Detail != "s.object" {
		b, _ := json.Marshal(schema.Children)
		t.Fatalf("schema children: %s", b)
	}

	web := example(t, "webapp/lib/web.star")
	c.openRaw(web, readExample(t, "webapp/lib/web.star"))
	c.docRequest("textDocument/documentSymbol", web, nil, &syms)
	kinds := map[string]int{}
	for _, s := range syms {
		kinds[s.Name] = s.Kind
	}
	if kinds["web_container"] != symFunction || kinds["SERVICE_PORT"] != symConstant || kinds["Container"] != 0 {
		t.Errorf("web.star symbols: %v", kinds)
	}

	var ws []symbolInformation
	c.call("workspace/symbol", map[string]any{"query": "webcont"}, &ws)
	if len(ws) == 0 || ws[0].Name != "web_container" || !strings.HasSuffix(ws[0].Location.URI, "/webapp/lib/web.star") {
		t.Errorf("workspace symbols = %+v", ws)
	}
}
