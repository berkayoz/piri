package lsp

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// at returns the position of the n-th (0-based) occurrence of needle in
// text, plus skip bytes.
func posOf(t *testing.T, text, needle string, n, skip int) Position {
	t.Helper()
	off := -1
	for i := 0; i <= n; i++ {
		j := strings.Index(text[off+1:], needle)
		if j < 0 {
			t.Fatalf("%q: occurrence %d not found", needle, i)
		}
		off += 1 + j
	}
	return newText(text, false).position(off + skip)
}

// openExample opens an example file with its content from disk.
func (c *client) openExample(rel string) (string, string) {
	c.t.Helper()
	path := example(c.t, rel)
	src := readExample(c.t, rel)
	c.openRaw(path, src)
	return path, src
}

// locs renders locations as "file:line" (1-based), relative to examples/.
func locs(t *testing.T, ls []Location) []string {
	root := example(t, "") + string(filepath.Separator)
	var out []string
	for _, l := range ls {
		out = append(out, strings.TrimPrefix(uriToPath(l.URI), root)+":"+jsonNum(l.Range.Start.Line+1))
	}
	sort.Strings(out)
	return out
}

func (c *client) references(path string, pos Position, decl bool) []Location {
	c.t.Helper()
	var out []Location
	c.docRequest("textDocument/references", path, map[string]any{"position": pos, "context": map[string]any{"includeDeclaration": decl}}, &out)
	return out
}

// callErr sends a request that may fail and returns its error message.
func (c *client) callErr(method string, params any, result any) string {
	c.t.Helper()
	c.id++
	id := json.RawMessage(jsonNum(c.id))
	data, _ := json.Marshal(params)
	body, _ := json.Marshal(&message{JSONRPC: "2.0", ID: &id, Method: method, Params: data})
	c.send(body)
	for {
		m, err := c.read()
		if err != nil {
			c.t.Fatalf("%s: %v", method, err)
		}
		if m.ID == nil || string(*m.ID) != string(id) {
			if m.ID == nil {
				c.notes = append(c.notes, m)
			}
			continue
		}
		if m.Error != nil {
			return m.Error.Message
		}
		if result != nil {
			raw, _ := json.Marshal(m.Result)
			_ = json.Unmarshal(raw, result)
		}
		return ""
	}
}

func (c *client) rename(path string, pos Position, newName string) (*workspaceEdit, string) {
	c.t.Helper()
	var edit *workspaceEdit
	msg := c.callErr("textDocument/rename", map[string]any{"textDocument": map[string]any{"uri": pathToURI(path)}, "position": pos, "newName": newName}, &edit)
	return edit, msg
}

// applied returns the files a workspace edit changes, edited, keyed by
// path relative to examples/.
func applied(t *testing.T, c *client, e *workspaceEdit) map[string]string {
	t.Helper()
	out := map[string]string{}
	for uri, edits := range e.Changes {
		p := uriToPath(uri)
		src, ok := c.s.readFile(p)
		if !ok {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			src = string(data)
		}
		rel, _ := filepath.Rel(example(t, ""), p)
		out[filepath.ToSlash(rel)] = applyEdits(src, edits)
	}
	return out
}

func sameList(t *testing.T, what string, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func TestReferences(t *testing.T) {
	c := newClient(t, nil)
	web, webSrc := c.openExample("webapp/lib/web.star")

	// An exported def: its definition, a call in its file, and the load
	// and call in the file that loads it.
	def := posOf(t, webSrc, "def web_container", 0, len("def "))
	sameList(t, "web_container", locs(t, c.references(web, def, true)),
		[]string{"webapp/lib/web.star:51", "webapp/lib/web.star:99", "webapp/lib/migrations.star:7", "webapp/lib/migrations.star:17"})
	sameList(t, "web_container without its declaration", locs(t, c.references(web, def, false)),
		[]string{"webapp/lib/web.star:99", "webapp/lib/migrations.star:7", "webapp/lib/migrations.star:17"})
	// The same from the loading file.
	mig, migSrc := c.openExample("webapp/lib/migrations.star")
	sameList(t, "web_container from a load", locs(t, c.references(mig, posOf(t, migSrc, "web_container(ctx)", 0, 1), true)),
		[]string{"webapp/lib/web.star:51", "webapp/lib/web.star:99", "webapp/lib/migrations.star:7", "webapp/lib/migrations.star:17"})

	// A local: only its own def.
	v := posOf(t, webSrc, "v = ctx.values", 1, 0) // in web_container
	got := locs(t, c.references(web, v, true))
	for _, l := range got {
		if l < "webapp/lib/web.star:49" || l > "webapp/lib/web.star:66" {
			t.Errorf("v in web_container: reference outside the def: %v", got)
			break
		}
	}

	// A values field, from the schema: ctx.values uses, validate's
	// argument, its s.error path, test values (direct and through a
	// variable) and values files. The Kubernetes "host" key of the
	// Ingress rule isn't one.
	schema, schemaSrc := c.openExample("webapp/schema.star")
	host := posOf(t, schemaSrc, "host = s.string", 0, 0)
	want := []string{
		"webapp/schema.star:35", "webapp/schema.star:57", "webapp/schema.star:58",
		"webapp/lib/ingress.star:16", "webapp/lib/ingress.star:24",
		"webapp/main.star:36",
		"webapp/tests/main_test.star:46",
		"webapp/tests/values/ingress.yaml:5",
	}
	sameList(t, "ingress.host", locs(t, c.references(schema, host, true)), want)
	// The same from a use and from a values file.
	ing, ingSrc := c.openExample("webapp/lib/ingress.star")
	sameList(t, "ingress.host from a use", locs(t, c.references(ing, posOf(t, ingSrc, "v.ingress.host", 0, len("v.ingress.")), true)), want)
	yml, ymlSrc := c.openExample("webapp/tests/values/ingress.yaml")
	sameList(t, "ingress.host from a values file", locs(t, c.references(yml, posOf(t, ymlSrc, "host:", 0, 0), true)), want)

	// Fields with the same name at other paths aren't references.
	img := posOf(t, schemaSrc, "image = s.object", 0, 0)
	sameList(t, "image", locs(t, c.references(schema, img, true)),
		[]string{"webapp/schema.star:5", "webapp/lib/web.star:53", "webapp/lib/web.star:56", "webapp/lib/web.star:57", "webapp/tests/main_test.star:16"})
}

func TestRename(t *testing.T) {
	c := newClient(t, nil)
	web, webSrc := c.openExample("webapp/lib/web.star")

	// An exported def.
	edit, msg := c.rename(web, posOf(t, webSrc, "def web_container", 0, len("def ")), "app_container")
	if msg != "" {
		t.Fatal(msg)
	}
	files := applied(t, c, edit)
	if len(files) != 2 {
		t.Errorf("files changed: %v", len(files))
	}
	for file, want := range map[string][]string{
		"webapp/lib/web.star":        {"def app_container(ctx: Ctx) -> Container:", `"containers": [app_container(ctx)]`},
		"webapp/lib/migrations.star": {`load("//lib/web.star", "RUN_AS_USER", "app_container")`, "container = app_container(ctx)"},
	} {
		for _, w := range want {
			if !strings.Contains(files[file], w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
		if strings.Contains(files[file], "web_container") {
			t.Errorf("%s still has web_container", file)
		}
	}

	// A values field, across Starlark and YAML.
	schema, schemaSrc := c.openExample("webapp/schema.star")
	edit, msg = c.rename(schema, posOf(t, schemaSrc, "host = s.string", 0, 0), "hostname")
	if msg != "" {
		t.Fatal(msg)
	}
	files = applied(t, c, edit)
	for file, want := range map[string][]string{
		"webapp/schema.star":               {"hostname = s.string(", "not v.ingress.hostname:", `s.error(".ingress.hostname", `},
		"webapp/lib/ingress.star":          {`"hosts": [v.ingress.hostname]`, `"host": v.ingress.hostname,`},
		"webapp/main.star":                 {"(scheme, v.ingress.hostname)"},
		"webapp/tests/main_test.star":      {`"hostname": "a.example.com"`},
		"webapp/tests/values/ingress.yaml": {"  hostname: shop.example.com"},
	} {
		for _, w := range want {
			if !strings.Contains(files[file], w) {
				t.Errorf("%s lacks %q:\n%s", file, w, files[file])
			}
		}
	}
	if len(files) != 5 {
		t.Errorf("files changed: %d", len(files))
	}

	// A parameter, renamed at a keyword argument.
	file := example(t, "webapp/lib/new.star")
	src := "def f(a, b = 1):\n    return a + b\n\nx = f(1, b = 2)\n"
	c.openRaw(file, src)
	edit, msg = c.rename(file, posOf(t, src, "b = 2", 0, 0), "step")
	if msg != "" {
		t.Fatal(msg)
	}
	if got, want := applyEdits(src, edit.Changes[pathToURI(file)]), "def f(a, step = 1):\n    return a + step\n\nx = f(1, step = 2)\n"; got != want {
		t.Errorf("parameter rename:\n%s\nwant:\n%s", got, want)
	}

	// Refused renames.
	for _, tc := range []struct {
		path string
		pos  Position
		name string
		want string
	}{
		{web, posOf(t, webSrc, "def web_container", 0, len("def ")), "web", "already defined"},
		{web, posOf(t, webSrc, "def web_container", 0, len("def ")), "len", "built-in"},
		{web, posOf(t, webSrc, "def web_container", 0, len("def ")), "1x", "valid name"},
		{web, posOf(t, webSrc, "def web_container", 0, len("def ")), "lambda", "valid name"},
		{schema, posOf(t, schemaSrc, "tag = s.string", 0, 0), "repository", "already have a field .image.repository"},
		{web, posOf(t, webSrc, "Deployment(", 0, 0), "Deploy", "Nothing to rename"},
		{web, posOf(t, webSrc, "fullname(ctx", 0, 0), "full", "@std"},
	} {
		if _, msg := c.rename(tc.path, tc.pos, tc.name); !strings.Contains(msg, tc.want) {
			t.Errorf("rename to %s: error %q, want %q", tc.name, msg, tc.want)
		}
	}

	// prepareRename gives the range and the current name.
	var prep prepareRenameResult
	if msg := c.callErr("textDocument/prepareRename", map[string]any{"textDocument": map[string]any{"uri": pathToURI(schema)}, "position": posOf(t, schemaSrc, "host = s.string", 0, 2)}, &prep); msg != "" {
		t.Fatal(msg)
	}
	if prep.Placeholder != "host" || prep.Range.Start.Character != 8 || prep.Range.End.Character != 12 {
		t.Errorf("prepareRename: %+v", prep)
	}
}

// Values passed through unannotated parameters have no known type;
// rename changes their attributes only with the user's confirmation.
// Through annotated ones (img: Image, a union of Values["...image"]
// types), they are references.
func TestRenamePossibleReferences(t *testing.T) {
	caps := map[string]any{"workspace": map[string]any{"workspaceEdit": map[string]any{
		"documentChanges": true, "changeAnnotationSupport": map[string]any{"groupsOnLabel": true},
	}}}
	// The lines of names.star that read img.tag.
	var tagLines []string
	for i, line := range strings.Split(readExample(t, "cert-manager/lib/names.star"), "\n") {
		if strings.Contains(line, "img.tag") {
			tagLines = append(tagLines, fmt.Sprintf("cert-manager/lib/names.star:%d", i+1))
		}
	}
	if len(tagLines) != 3 {
		t.Fatalf("names.star reads img.tag on %d lines, want 3", len(tagLines))
	}
	for _, typed := range []bool{true, false} {
		for _, annotations := range []bool{true, false} {
			var c *client
			if annotations {
				c = newClientCaps(t, nil, caps)
			} else {
				c = newClient(t, nil)
			}
			if !typed {
				names := readExample(t, "cert-manager/lib/names.star")
				c.openRaw(example(t, "cert-manager/lib/names.star"), strings.Replace(names, "img: Image", "img", 1))
			}
			schema, src := c.openExample("cert-manager/schema.star")
			pos := posOf(t, src, "tag = s.string", 0, 0)
			// Find references: exact only.
			want := []string{"cert-manager/schema.star:43"}
			if typed {
				want = append(want, tagLines...)
			}
			sameList(t, "image.tag", locs(t, c.references(schema, pos, true)), want)
			edit, msg := c.rename(schema, pos, "version")
			if msg != "" {
				t.Fatal(msg)
			}
			maybe := map[string]int{}
			sure := map[string]int{}
			if annotations && !typed {
				if len(edit.Changes) != 0 || !edit.ChangeAnnotations[maybeAnnotation].NeedsConfirmation {
					t.Fatalf("edit: %+v", edit)
				}
			}
			for _, dc := range edit.DocumentChanges {
				rel, _ := filepath.Rel(example(t, ""), uriToPath(dc.TextDocument.URI))
				for _, e := range dc.Edits {
					if e.AnnotationID == maybeAnnotation {
						maybe[rel]++
					} else {
						sure[rel]++
					}
				}
			}
			for uri, es := range edit.Changes {
				rel, _ := filepath.Rel(example(t, ""), uriToPath(uri))
				sure[rel] += len(es)
			}
			wantSure := map[string]int{"cert-manager/schema.star": 1}
			wantMaybe := map[string]int{}
			switch {
			case typed:
				wantSure["cert-manager/lib/names.star"] = 3
			case annotations:
				wantMaybe["cert-manager/lib/names.star"] = 3
			}
			if !maps.Equal(sure, wantSure) || !maps.Equal(maybe, wantMaybe) {
				t.Errorf("typed %v, annotations %v: edits %v, possible %v; want %v, %v", typed, annotations, sure, maybe, wantSure, wantMaybe)
			}
		}
	}
}

func TestDocumentHighlight(t *testing.T) {
	c := newClient(t, nil)
	web, webSrc := c.openExample("webapp/lib/web.star")
	var hs []documentHighlight
	c.docRequest("textDocument/documentHighlight", web, map[string]any{"position": posOf(t, webSrc, "tag = v.image.tag", 0, 0)}, &hs)
	// tag = ... (write), tag = tag (the keyword is a Container field, the
	// value reads the variable).
	if len(hs) != 2 || hs[0].Kind != highlightWrite || hs[1].Kind != highlightRead {
		t.Errorf("highlights: %+v", hs)
	}
	// Not on a name: none.
	c.docRequest("textDocument/documentHighlight", web, map[string]any{"position": Position{}}, &hs)
	if len(hs) != 0 {
		t.Errorf("highlights at a comment: %+v", hs)
	}
}

func TestCallHierarchy(t *testing.T) {
	c := newClient(t, nil)
	web, webSrc := c.openExample("webapp/lib/web.star")
	var items []callHierarchyItem
	c.docRequest("textDocument/prepareCallHierarchy", web, map[string]any{"position": posOf(t, webSrc, "web_container(ctx)]", 0, 0)}, &items)
	if len(items) != 1 || items[0].Name != "web_container" {
		t.Fatalf("prepare: %+v", items)
	}
	var in []callHierarchyIncomingCall
	c.call("callHierarchy/incomingCalls", map[string]any{"item": items[0]}, &in)
	var callers []string
	for _, call := range in {
		callers = append(callers, call.From.Name)
	}
	sameList(t, "callers", sortStrings(callers), []string{"migration_job", "web"})

	var outc []callHierarchyOutgoingCall
	c.call("callHierarchy/outgoingCalls", map[string]any{"item": items[0]}, &outc)
	var callees []string
	for _, call := range outc {
		callees = append(callees, call.To.Name)
	}
	for _, want := range []string{"Container", "format", "_env", "http"} {
		if !containsString(callees, want) {
			t.Errorf("callees lack %s: %v", want, callees)
		}
	}
}

func sortStrings(xs []string) []string {
	sort.Strings(xs)
	return xs
}

// Test files type t, and dicts assigned to variables get the type their
// uses expect.
func TestTestFiles(t *testing.T) {
	c := newClient(t, nil)
	file := example(t, "webapp/tests/new_test.star")
	wantLabels(t, c.complete(file, "def test_x(t):\n    t.‸"), "render", "eq", "snapshot", "package")
	wantLabels(t, c.complete(file, "def test_x(t):\n    t.render(values = {\"‸\"})"), "ingress", "replicas")
	wantLabels(t, c.complete(file, "def test_x(t):\n    values = {\"ingress\": {\"‸\"}}\n    t.render(values = values)\n"), "enabled", "host")
	// Outside tests/, t is just a parameter.
	noLabels(t, c.complete(example(t, "webapp/lib/new.star"), "def test_x(t):\n    t.‸"), "render")
}
