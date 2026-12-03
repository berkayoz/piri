// Package lsp implements piri-lsp, a language server for piri packages:
// completion, hover and go to definition in Starlark files (@k8s fields,
// ctx, the schema DSL, @std) and values files, plus diagnostics from
// parsing and `piri lint`. It isn't part of the piri CLI; cmd/piri-lsp
// runs it over stdio.
package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"piri.dev/piri/internal/version"
)

// Server is a language server session.
type Server struct {
	conn *conn
	log  io.Writer
	utf8 bool // positions count UTF-8 bytes
	// annotations: the client supports change annotations in workspace
	// edits (rename asks before applying possible references).
	annotations bool

	docs   map[string]*document // by path
	models map[string]*model    // by package root

	diags *diagStore

	roots []string // workspace folders

	initialized bool
	shutdown    bool
	// lintSync makes lint runs synchronous and lintOff turns them off
	// (tests).
	lintSync, lintOff bool
}

// document is an open text document.
type document struct {
	uri, path string
	version   int
	t         *text
}

func (d *document) name() string { return filepath.Base(d.path) }

// Serve runs a server on r and w until the client exits. log receives
// internal errors.
func Serve(r io.Reader, w io.Writer, log io.Writer) error {
	s := newServer(r, w, log)
	return s.run()
}

func newServer(r io.Reader, w io.Writer, log io.Writer) *Server {
	if log == nil {
		log = io.Discard
	}
	s := &Server{
		conn:   newConn(r, w),
		log:    log,
		docs:   map[string]*document{},
		models: map[string]*model{},
	}
	s.diags = newDiagStore(s)
	return s
}

// errExit ends the session.
var errExit = errors.New("exit")

func (s *Server) run() error {
	defer func() {
		for _, m := range s.models {
			m.close()
		}
	}()
	for {
		m, err := s.conn.read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if re, ok := err.(*rpcError); ok {
				s.conn.reply(nil, nil, re)
				continue
			}
			return err
		}
		if err := s.handle(m); err == errExit {
			if s.shutdown {
				return nil
			}
			return errors.New("exit without shutdown")
		}
	}
}

func (s *Server) handle(m *message) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(s.log, "piri-lsp: %s: panic: %v\n", m.Method, r)
			if m.ID != nil {
				s.conn.reply(m.ID, nil, &rpcError{Code: -32603, Message: fmt.Sprint(r)})
			}
			err = nil
		}
	}()
	if m.ID == nil {
		return s.notification(m)
	}
	result, rerr := s.request(m)
	return s.conn.reply(m.ID, result, rerr)
}

func (s *Server) request(m *message) (any, error) {
	if m.Method == "initialize" {
		var p initializeParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		return s.initialize(p), nil
	}
	if !s.initialized {
		return nil, &rpcError{Code: codeServerNotInit, Message: "server not initialized"}
	}
	switch m.Method {
	case "shutdown":
		s.shutdown = true
		return nil, nil
	case "textDocument/completion":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		return s.completion(p), nil
	case "textDocument/hover":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if h := s.hover(p); h != nil {
			return h, nil
		}
		return nil, nil
	case "textDocument/definition":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		return s.definition(p), nil
	case "textDocument/formatting":
		var p struct {
			TextDocument textDocumentIdentifier `json:"textDocument"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			return s.format(d), nil
		}
		return []textEdit{}, nil
	case "textDocument/signatureHelp":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			if h := s.signatureHelp(d, d.t.offset(p.Position)); h != nil {
				return h, nil
			}
		}
		return nil, nil
	case "textDocument/codeAction":
		var p codeActionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			return s.codeActions(d, p), nil
		}
		return []codeAction{}, nil
	case "textDocument/documentSymbol":
		var p struct {
			TextDocument textDocumentIdentifier `json:"textDocument"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			return s.documentSymbols(d), nil
		}
		return []documentSymbol{}, nil
	case "workspace/symbol":
		var p struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		return s.workspaceSymbols(p.Query), nil
	case "textDocument/references":
		var p referenceParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			return s.referencesAt(d, p.Position, p.Context.IncludeDeclaration), nil
		}
		return []Location{}, nil
	case "textDocument/documentHighlight":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			return s.highlights(d, p.Position), nil
		}
		return []documentHighlight{}, nil
	case "textDocument/prepareRename", "textDocument/rename":
		var p renameParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		d := s.docs[uriToPath(p.TextDocument.URI)]
		if d == nil {
			return nil, &rpcError{Code: codeRequestFailed, Message: "document not open"}
		}
		var res any
		var err error
		if m.Method == "textDocument/prepareRename" {
			res, err = s.prepareRename(d, p.Position)
		} else {
			res, err = s.rename(d, p.Position, p.NewName)
		}
		if err != nil {
			return nil, &rpcError{Code: codeRequestFailed, Message: err.Error()}
		}
		return res, nil
	case "textDocument/prepareCallHierarchy":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if d := s.docs[uriToPath(p.TextDocument.URI)]; d != nil {
			if items := s.prepareCallHierarchy(d, p.Position); len(items) > 0 {
				return items, nil
			}
		}
		return nil, nil
	case "callHierarchy/incomingCalls", "callHierarchy/outgoingCalls":
		var p struct {
			Item callHierarchyItem `json:"item"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		if m.Method == "callHierarchy/incomingCalls" {
			return s.incomingCalls(p.Item), nil
		}
		return s.outgoingCalls(p.Item), nil
	case "textDocument/typeDefinition":
		var p textDocumentPositionParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		return s.typeDefinition(p), nil
	}
	return nil, &rpcError{Code: codeMethodNotFound, Message: "method not supported: " + m.Method}
}

func (s *Server) notification(m *message) error {
	switch m.Method {
	case "exit":
		return errExit
	case "initialized", "$/cancelRequest", "$/setTrace", "workspace/didChangeConfiguration":
	case "textDocument/didOpen":
		var p didOpenParams
		if json.Unmarshal(m.Params, &p) == nil {
			s.didOpen(p)
		}
	case "textDocument/didChange":
		var p didChangeParams
		if json.Unmarshal(m.Params, &p) == nil {
			s.didChange(p)
		}
	case "textDocument/didSave":
		var p didSaveParams
		if json.Unmarshal(m.Params, &p) == nil {
			s.didSave(p)
		}
	case "textDocument/didClose":
		var p didCloseParams
		if json.Unmarshal(m.Params, &p) == nil {
			s.didClose(p)
		}
	}
	return nil
}

func (s *Server) initialize(p initializeParams) *initializeResult {
	s.initialized = true
	for _, f := range p.WorkspaceFolders {
		if d := uriToPath(f.URI); d != "" {
			s.roots = append(s.roots, d)
		}
	}
	if len(s.roots) == 0 && p.RootURI != "" {
		if d := uriToPath(p.RootURI); d != "" {
			s.roots = append(s.roots, d)
		}
	}
	we := p.Capabilities.Workspace.WorkspaceEdit
	s.annotations = we.DocumentChanges && len(we.ChangeAnnotationSupport) > 0 && string(we.ChangeAnnotationSupport) != "null"
	enc := "utf-16"
	for _, e := range p.Capabilities.General.PositionEncodings {
		if e == "utf-8" {
			s.utf8, enc = true, "utf-8"
		}
	}
	return &initializeResult{
		Capabilities: serverCapabilities{
			PositionEncoding:   enc,
			TextDocumentSync:   textDocumentSync{OpenClose: true, Change: 2, Save: true},
			CompletionProvider: completionProvider{TriggerCharacters: []string{".", "\"", "/", "=", " ", ":", "-", "("}},
			HoverProvider:      true,
			DefinitionProvider: true,
			TypeDefProvider:    true,
			FormattingProvider: true,
			SignatureHelp:      signatureProvider{TriggerCharacters: []string{"(", ","}, RetriggerCharacters: []string{"="}},
			CodeAction:         codeActionProvider{CodeActionKinds: []string{kindQuickFix, kindOrganizeImports}},
			DocumentSymbol:     true,
			WorkspaceSymbol:    true,
			References:         true,
			DocumentHighlight:  true,
			Rename:             renameProvider{PrepareProvider: true},
			CallHierarchy:      true,
		},
		ServerInfo: serverInfo{Name: "piri-lsp", Version: version.Version},
	}
}

// Documents.

func (s *Server) didOpen(p didOpenParams) {
	path := uriToPath(p.TextDocument.URI)
	if path == "" {
		return
	}
	d := &document{uri: p.TextDocument.URI, path: path, version: p.TextDocument.Version, t: newText(p.TextDocument.Text, s.utf8)}
	s.docs[path] = d
	s.checkLive(d)
	if root := packageRoot(path); root != "" && !s.diags.linted(root) {
		s.diags.lint(root)
	}
}

func (s *Server) didChange(p didChangeParams) {
	d := s.docs[uriToPath(p.TextDocument.URI)]
	if d == nil {
		return
	}
	src := d.t.src
	for _, c := range p.ContentChanges {
		if c.Range == nil {
			src = c.Text
			continue
		}
		t := newText(src, s.utf8)
		start, end := t.offset(c.Range.Start), t.offset(c.Range.End)
		if end < start {
			start, end = end, start
		}
		src = src[:start] + c.Text + src[end:]
	}
	d.t = newText(src, s.utf8)
	d.version = p.TextDocument.Version
	s.checkLive(d)
}

func (s *Server) didSave(p didSaveParams) {
	path := uriToPath(p.TextDocument.URI)
	for root, m := range s.models {
		if within(root, path) || m.contains(path) {
			m.stale = true
		}
	}
	if root := packageRoot(path); root != "" {
		s.diags.lint(root)
		// Packages that depend on this one (path dependencies) are
		// re-linted too.
		var dependents []string
		for r, m := range s.models {
			if r != root && m.contains(path) {
				dependents = append(dependents, r)
			}
		}
		for _, r := range dependents {
			s.diags.lint(r)
		}
	}
	if d := s.docs[path]; d != nil {
		s.checkLive(d)
	}
}

func (s *Server) didClose(p didCloseParams) {
	path := uriToPath(p.TextDocument.URI)
	delete(s.docs, path)
	s.diags.setLive(p.TextDocument.URI, nil)
}

// readFile returns an open document's text, else the file's content.
func (s *Server) readFile(p string) (string, bool) {
	if d := s.docs[p]; d != nil {
		return d.t.src, true
	}
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() || fi.Size() > 8<<20 {
		return "", false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// modelFor returns the model of the package containing file, or nil.
func (s *Server) modelFor(file string) *model {
	root := packageRoot(file)
	if root == "" {
		return nil
	}
	m := s.models[root]
	if m == nil || m.stale {
		if m != nil {
			m.close()
		}
		m = buildModel(root)
		s.models[root] = m
		if m.err != nil {
			fmt.Fprintf(s.log, "piri-lsp: %s: %v\n", root, m.err)
		}
	}
	return m
}

// Requests.

type fileKind int

const (
	fileOther fileKind = iota
	fileStar
	fileYAML
)

func kindOf(path string) fileKind {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".star":
		return fileStar
	case ".yaml", ".yml":
		return fileYAML
	}
	return fileOther
}

func (s *Server) completion(p textDocumentPositionParams) *completionList {
	out := &completionList{Items: []completionItem{}}
	d := s.docs[uriToPath(p.TextDocument.URI)]
	if d == nil {
		return out
	}
	off := d.t.offset(p.Position)
	switch kindOf(d.path) {
	case fileStar:
		out.Items = append(out.Items, s.completeStar(d, off)...)
		for _, it := range out.Items {
			if len(it.AdditionalTextEdits) > 0 {
				out.IsIncomplete = true // auto-imports are filtered by the prefix
				break
			}
		}
	case fileYAML:
		out.Items = append(out.Items, s.completeValues(d, off)...)
	}
	return out
}

func (s *Server) hover(p textDocumentPositionParams) *hover {
	d := s.docs[uriToPath(p.TextDocument.URI)]
	if d == nil {
		return nil
	}
	off := d.t.offset(p.Position)
	if v, mod, ok := stubFile(d.path); ok {
		return s.stubHover(d, off, v, mod)
	}
	switch kindOf(d.path) {
	case fileStar:
		return s.hoverStar(d, off)
	case fileYAML:
		return s.hoverValues(d, off)
	}
	return nil
}

func (s *Server) definition(p textDocumentPositionParams) []Location {
	d := s.docs[uriToPath(p.TextDocument.URI)]
	if d == nil {
		return []Location{}
	}
	off := d.t.offset(p.Position)
	var out []Location
	if v, mod, ok := stubFile(d.path); ok {
		out = s.stubDefinition(d, off, v, mod)
		if out == nil {
			out = []Location{}
		}
		return out
	}
	switch kindOf(d.path) {
	case fileStar:
		out = s.definitionStar(d, off)
	case fileYAML:
		out = s.definitionValues(d, off)
	}
	if out == nil {
		out = []Location{}
	}
	return out
}

func (s *Server) typeDefinition(p textDocumentPositionParams) []Location {
	d := s.docs[uriToPath(p.TextDocument.URI)]
	if d == nil {
		return []Location{}
	}
	off := d.t.offset(p.Position)
	var out []Location
	if v, mod, ok := stubFile(d.path); ok {
		out = s.stubDefinition(d, off, v, mod)
	} else {
		switch kindOf(d.path) {
		case fileStar:
			out = s.typeDefinitionStar(d, off)
		case fileYAML:
			out = s.typeDefinitionValues(d, off)
		}
	}
	if out == nil {
		out = []Location{}
	}
	return out
}
