package lsp

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// client drives a server in-process over the base protocol.
type client struct {
	t     *testing.T
	s     *Server
	w     io.WriteCloser
	r     *conn
	id    int
	notes []*message
	msgs  chan *message
	done  chan error
}

func newClient(t *testing.T, init func(*Server)) *client {
	t.Helper()
	return newClientCaps(t, init, nil)
}

// newClientCaps starts a client that declares capabilities.
func newClientCaps(t *testing.T, init func(*Server), caps map[string]any) *client {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir()) // @std and @k8s stubs
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	s := newServer(sr, sw, &testLog{t})
	s.lintOff = true
	if init != nil {
		init(s)
	}
	c := &client{t: t, s: s, w: cw, r: newConn(cr, io.Discard), done: make(chan error, 1), msgs: make(chan *message, 1024)}
	go func() { c.done <- s.run(); sw.Close() }()
	go func() {
		defer close(c.msgs)
		for {
			m, err := c.r.read()
			if err != nil {
				return
			}
			c.msgs <- m
		}
	}()
	t.Cleanup(func() {
		c.call("shutdown", nil, nil)
		c.notify("exit", nil)
		cw.Close()
		if err := <-c.done; err != nil {
			t.Errorf("server: %v", err)
		}
	})
	c.call("initialize", map[string]any{"rootUri": pathToURI(filepath.Join(repoRoot(t), "examples")), "capabilities": caps}, nil)
	c.notify("initialized", map[string]any{})
	return c
}

type testLog struct{ t *testing.T }

func (l *testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

func (c *client) notify(method string, params any) {
	c.t.Helper()
	data, _ := json.Marshal(params)
	body, _ := json.Marshal(&message{JSONRPC: "2.0", Method: method, Params: data})
	c.send(body)
}

func (c *client) send(body []byte) {
	c.t.Helper()
	if _, err := io.WriteString(c.w, "Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+string(body)); err != nil {
		c.t.Fatal(err)
	}
}

func jsonNum(n int) string { return strconv.Itoa(n) }

// flush waits until the server has handled every earlier message.
func (c *client) flush() {
	c.t.Helper()
	var h *hover
	c.call("textDocument/hover", map[string]any{"textDocument": map[string]any{"uri": "file:///nonexistent"}, "position": Position{}}, &h)
}

// call sends a request and decodes its result into result.
func (c *client) call(method string, params any, result any) {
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
		if m.ID == nil {
			c.notes = append(c.notes, m)
			continue
		}
		if string(*m.ID) != string(id) {
			continue
		}
		if m.Error != nil {
			c.t.Fatalf("%s: %v", method, m.Error.Message)
		}
		if result != nil {
			raw, _ := json.Marshal(m.Result)
			if err := json.Unmarshal(raw, result); err != nil {
				c.t.Fatalf("%s: decoding result: %v", method, err)
			}
		}
		return
	}
}

func (c *client) read() (*message, error) {
	m, ok := <-c.msgs
	if !ok {
		return nil, io.EOF
	}
	return m, nil
}

// open opens path with text. A cursor mark ("‸") in text marks the cursor; open returns
// its position.
func (c *client) open(path, text string) Position {
	c.t.Helper()
	off := strings.Index(text, cursor)
	if off >= 0 {
		text = text[:off] + text[off+len(cursor):]
	}
	c.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
		"uri": pathToURI(path), "languageId": "starlark", "version": 1, "text": text,
	}})
	if off < 0 {
		return Position{}
	}
	return newText(text, false).position(off)
}

// openRaw opens path with text as is (no cursor marker).
func (c *client) openRaw(path, text string) {
	c.t.Helper()
	c.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
		"uri": pathToURI(path), "languageId": "starlark", "version": 1, "text": text,
	}})
}

func (c *client) complete(path, text string) []completionItem {
	c.t.Helper()
	pos := c.open(path, text)
	var list completionList
	c.call("textDocument/completion", map[string]any{"textDocument": map[string]any{"uri": pathToURI(path)}, "position": pos}, &list)
	return list.Items
}

func (c *client) hover(path, text string) string {
	c.t.Helper()
	pos := c.open(path, text)
	var h *hover
	c.call("textDocument/hover", map[string]any{"textDocument": map[string]any{"uri": pathToURI(path)}, "position": pos}, &h)
	if h == nil {
		return ""
	}
	return h.Contents.Value
}

func (c *client) definition(path, text string) []Location {
	c.t.Helper()
	pos := c.open(path, text)
	var locs []Location
	c.call("textDocument/definition", map[string]any{"textDocument": map[string]any{"uri": pathToURI(path)}, "position": pos}, &locs)
	return locs
}

// diagnostics returns the last diagnostics published for path.
func (c *client) diagnostics(path string) []diagnostic {
	c.t.Helper()
	c.flush()
	var out []diagnostic
	for _, m := range c.notes {
		if m.Method != "textDocument/publishDiagnostics" {
			continue
		}
		var p publishDiagnosticsParams
		_ = json.Unmarshal(m.Params, &p)
		if p.URI == pathToURI(path) {
			out = p.Diagnostics
		}
	}
	return out
}

func repoRoot(t *testing.T) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func example(t *testing.T, rel string) string {
	return filepath.Join(repoRoot(t), "examples", filepath.FromSlash(rel))
}

func labels(items []completionItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Label)
	}
	return out
}

func wantLabels(t *testing.T, items []completionItem, want ...string) {
	t.Helper()
	have := map[string]bool{}
	for _, it := range items {
		have[it.Label] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("completion lacks %q; got %v", w, truncateList(labels(items)))
		}
	}
}

func noLabels(t *testing.T, items []completionItem, unwanted ...string) {
	t.Helper()
	for _, it := range items {
		for _, u := range unwanted {
			if it.Label == u {
				t.Errorf("completion has %q", u)
			}
		}
	}
}

func truncateList(xs []string) []string {
	if len(xs) > 40 {
		return append(xs[:40:40], "...")
	}
	return xs
}

func readExample(t *testing.T, rel string) string {
	data, err := os.ReadFile(example(t, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// cursor marks the cursor in test texts; it occurs in no example file.
const cursor = "‸"
