package lsp

import (
	"strings"
	"unicode/utf16"

	"go.starlark.net/syntax"
)

// Signature help: the parameters of the call around the cursor, with the
// one being typed highlighted.

func (s *Server) signatureHelp(doc *document, off int) *signatureHelp {
	if kindOf(doc.path) != fileStar {
		return nil
	}
	a := s.newAnalysis(s.modelFor(doc.path))
	p := parseAt(doc.name(), doc.t.src, off, true)
	if p.ast == nil {
		return nil
	}
	f := a.newFile(doc.path, p.src)
	f.ast = p.ast
	a.files[doc.path] = f
	chain := markNode(p.ast)
	if len(chain) == 0 {
		return nil
	}
	mark := chain[len(chain)-1]
	// The innermost call whose arguments hold the cursor.
	for i := len(chain) - 2; i >= 0; i-- {
		call, ok := chain[i].(*syntax.CallExpr)
		if !ok || chain[i+1] == call.Fn {
			continue
		}
		sig := a.signature(a.typeOf(f, call.Fn, 0))
		if sig == nil {
			return nil
		}
		active := sig.active(call, chain[i+1], mark)
		if active < 0 {
			active = len(sig.names) // out of range: none is highlighted
		}
		return &signatureHelp{Signatures: []signatureInformation{sig.info}, ActiveParameter: active}
	}
	return nil
}

// sig is a signature and its parameter names, in label order.
type sig struct {
	info  signatureInformation
	names []string
	// positional: parameters can be passed by position (defs and
	// built-ins); constructors take keyword arguments only.
	positional bool
}

// signature describes a callable.
func (a *analysis) signature(t typ) *sig {
	var label string
	var params []item
	var doc string
	positional := true
	switch t := t.(type) {
	case *ctorT:
		params, doc, positional = a.kwargs(t), ctorDoc(t), false
		label = t.name + "("
	case *funcT:
		params, doc = a.kwargs(t), t.doc
		if t.sig != "" && allIn(t.sig, params) {
			label = t.sig
		} else {
			label = t.name + "("
		}
	default:
		return nil
	}
	s := &sig{positional: positional}
	built := strings.HasSuffix(label, "(")
	for i, p := range params {
		if built {
			if i > 0 {
				label += ", "
			}
			label += p.name
		}
		s.names = append(s.names, p.name)
	}
	if built {
		label += ")"
	}
	s.info = signatureInformation{Label: label}
	if doc != "" {
		s.info.Documentation = &markupContent{Kind: "markdown", Value: doc}
	}
	// Parameter ranges, in UTF-16 units of the label.
	open := strings.IndexByte(label, '(') + 1
	from := open
	for _, p := range params {
		i := indexName(label, p.name, from)
		if i < 0 {
			i = indexName(label, p.name, open)
		}
		if i < 0 {
			continue
		}
		pi := parameterInformation{Label: [2]int{utf16Len16(label[:i]), utf16Len16(label[:i+len(p.name)])}}
		if p.doc != "" {
			d := p.doc
			if p.detail != "" {
				d = "`" + p.detail + "`\n\n" + d
			}
			pi.Documentation = &markupContent{Kind: "markdown", Value: d}
		} else if p.detail != "" {
			pi.Documentation = &markupContent{Kind: "markdown", Value: "`" + p.detail + "`"}
		}
		s.info.Parameters = append(s.info.Parameters, pi)
		from = i + len(p.name)
	}
	return s
}

func allIn(label string, params []item) bool {
	for _, p := range params {
		if indexName(label, p.name, 0) < 0 {
			return false
		}
	}
	return true
}

// indexName finds name as a whole word in label at or after from.
func indexName(label, name string, from int) int {
	for i := from; i <= len(label)-len(name); {
		j := strings.Index(label[i:], name)
		if j < 0 {
			return -1
		}
		j += i
		before := j == 0 || !isIdent(label[j-1])
		after := j+len(name) == len(label) || !isIdent(label[j+len(name)])
		if before && after {
			return j
		}
		i = j + 1
	}
	return -1
}

func utf16Len16(s string) int { return len(utf16.Encode([]rune(s))) }

// active returns the index of the parameter the cursor is on, or -1.
// arg is the call argument holding the cursor.
func (s *sig) active(call *syntax.CallExpr, arg, mark syntax.Node) int {
	index := func(name string) int {
		for i, n := range s.names {
			if n == name {
				return i
			}
		}
		return -1
	}
	if b, ok := arg.(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
		if id, ok := b.X.(*syntax.Ident); ok {
			if id == mark {
				return prefixIndex(s.names, strings.TrimSuffix(id.Name, cursorMark))
			}
			return index(id.Name)
		}
	}
	// A positional argument, possibly a keyword being typed.
	if id, ok := arg.(*syntax.Ident); ok && id == mark {
		if prefix := strings.TrimSuffix(id.Name, cursorMark); prefix != "" || !s.positional {
			if i := prefixIndex(s.names, prefix); i >= 0 || !s.positional {
				return i
			}
		}
	}
	if !s.positional {
		return -1
	}
	n := 0
	for _, a := range call.Args {
		if a == arg {
			return min(n, len(s.names)-1)
		}
		if b, ok := a.(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
			return -1 // a positional argument after a keyword argument
		}
		n++
	}
	return -1
}

// prefixIndex is the first name with the prefix, or -1.
func prefixIndex(names []string, prefix string) int {
	if prefix == "" {
		return -1
	}
	for i, n := range names {
		if strings.HasPrefix(n, prefix) {
			return i
		}
	}
	return -1
}
