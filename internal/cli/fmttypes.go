package cli

import (
	"bytes"
	"fmt"
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/eval"
)

// buildtools doesn't parse string literals as type arguments
// (Values["image.tag"], ServiceMonitor["spec.endpoints[]"]), which
// piri's dialect accepts. Format replaces them with placeholder names
// for buildtools (hideTypeStrings) and puts them back in its output
// (restoreTypeStrings).

// hideTypeStrings returns data with the string literals of its type
// expressions replaced by placeholders, and the literals by placeholder.
// Files that don't parse are returned unchanged, for buildtools to
// report.
func hideTypeStrings(path string, data []byte) ([]byte, map[string]string) {
	if !bytes.ContainsAny(data, `"'`) {
		return data, nil
	}
	f, err := eval.FileOptions.Parse(path, data, 0)
	if err != nil {
		return data, nil
	}
	var lits []*syntax.Literal
	var inType func(t syntax.Expr)
	inType = func(t syntax.Expr) {
		if t == nil {
			return
		}
		syntax.Walk(t, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.Literal:
				if n.Token == syntax.STRING {
					lits = append(lits, n)
				}
			case *syntax.DictEntry:
				// struct[{"name": str}]: buildtools parses the keys.
				inType(n.Value)
				return false
			}
			return true
		})
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.DefStmt:
			for _, t := range n.ParamTypes {
				inType(t)
			}
			inType(n.ResultType)
		case *syntax.AssignStmt:
			inType(n.Type)
		case *syntax.TypeAliasStmt:
			inType(n.Value)
		case *syntax.CastExpr:
			inType(n.Type)
		case *syntax.IsInstanceExpr:
			inType(n.Type)
		}
		return true
	})
	if len(lits) == 0 {
		return data, nil
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	offset := func(p syntax.Position) int {
		off := 0
		for _, l := range lines[:p.Line-1] {
			off += len(l)
		}
		// Columns count runes.
		return off + len(string([]rune(string(lines[p.Line-1]))[:p.Col-1]))
	}
	prefix := "__piri_type_arg_"
	for bytes.Contains(data, []byte(prefix)) {
		prefix += "_"
	}
	out := make([]byte, 0, len(data))
	strs := make(map[string]string, len(lits))
	last := 0
	for i, l := range lits {
		start, end := l.Span()
		from, to := offset(start), offset(end)
		if from < last {
			return data, nil // not in source order: leave it to buildtools
		}
		name := fmt.Sprintf("%s%d_", prefix, i) // no name is a prefix of another
		strs[name] = syntax.Quote(l.Value.(string), false)
		out = append(append(out, data[last:from]...), name...)
		last = to
	}
	return append(out, data[last:]...), strs
}

// restoreTypeStrings puts the literals hideTypeStrings replaced back.
func restoreTypeStrings(data []byte, strs map[string]string) []byte {
	if len(strs) == 0 {
		return data
	}
	pairs := make([]string, 0, 2*len(strs))
	for name, lit := range strs {
		pairs = append(pairs, name, lit)
	}
	return []byte(strings.NewReplacer(pairs...).Replace(string(data)))
}
