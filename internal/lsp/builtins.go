package lsp

import (
	"sort"

	"go.starlark.net/starlark"
)

// Descriptions of Starlark's built-in types (the checker types piri's
// built-ins: see view.go).

var (
	stringT = &basicT{name: "string"}
	intT    = &basicT{name: "int"}
	boolT   = &basicT{name: "bool"}
	listT   = &basicT{name: "list"}
	dictT   = &basicT{name: "dict"}
	bytesT  = &basicT{name: "bytes"}
)

var keywords = []string{"and", "break", "continue", "def", "elif", "else", "for", "if", "in", "lambda", "load", "not", "or", "pass", "return"}

// methods lists the methods of a Starlark built-in type.
func methods(typeName string) []string {
	var v starlark.HasAttrs
	switch typeName {
	case "string":
		v = starlark.String("")
	case "list":
		v = starlark.NewList(nil)
	case "dict":
		v = starlark.NewDict(0)
	case "bytes":
		v = starlark.Bytes("")
	default:
		return nil
	}
	names := v.AttrNames()
	sort.Strings(names)
	return names
}
