package eval

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/stdlib"
)

// source returns the text of a file as seen in Starlark positions
// ("main.star", "lib/x.star", "@std//names.star").
func (e *Evaluator) source(file string) ([]byte, bool) {
	if strings.HasPrefix(file, "@std//") {
		src, ok := stdlib.Source(strings.TrimSuffix(strings.TrimPrefix(file, "@std//"), ".star"))
		return []byte(src), ok
	}
	s, rel := e.ScopeOf(file)
	if s == nil {
		return nil, false
	}
	if s.ext != nil {
		src, ok := s.ext.files[rel]
		return []byte(src), ok
	}
	b, err := s.Package().ReadFile(rel)
	return b, err == nil
}

func (e *Evaluator) parsed(file string) *syntax.File {
	if f, ok := e.asts[file]; ok {
		return f
	}
	var f *syntax.File
	if src, ok := e.source(file); ok {
		f, _ = FileOptions.Parse(file, src, 0)
	}
	e.asts[file] = f
	return f
}

func (e *Evaluator) sourceLine(file string, line int) string {
	src, ok := e.source(file)
	if !ok || line < 1 {
		return ""
	}
	lines := strings.Split(string(src), "\n")
	if line > len(lines) {
		return ""
	}
	return strings.TrimRight(lines[line-1], "\r")
}

// Loc converts a Starlark position into a location. Files of dependencies
// are shown package-relative, with the package's name@version.
func (e *Evaluator) Loc(p syntax.Position) diag.Location {
	loc := diag.Location{File: p.Filename(), Line: int(p.Line), Col: int(p.Col)}
	if s, rel := e.ScopeOf(loc.File); s != nil && s.ext != nil {
		loc.File = s.ext.display(rel)
	} else if s != nil && !s.IsRoot() {
		loc.Package, loc.File = s.Label, rel
	}
	return loc
}

// Locate returns a location with its source excerpt for a Starlark
// position. When p is the start of a call or dict literal and msg names a
// field, the location narrows to that field.
func (e *Evaluator) Locate(p syntax.Position, msg string) (diag.Location, string) {
	if !p.IsValid() {
		return diag.Location{}, ""
	}
	loc, file := e.Loc(p), p.Filename()
	if name := offendingName(msg); name != "" {
		if fp, span, ok := e.findArg(p, name); ok {
			loc, file = e.Loc(fp), fp.Filename()
			loc.Span = span
		}
	}
	return loc, e.sourceLine(file, loc.Line)
}

// Diagnose converts an evaluation error into a diagnostic. The location is
// the innermost frame in package (or @std) code; when that frame is a call,
// the location narrows to the offending keyword argument or dict key.
//
// The result is a *diag.Diagnostic, or a diag.List when a builtin failed
// with several diagnostics.
func (e *Evaluator) Diagnose(stage string, err error) error {
	return e.diagnose(stage, err)
}

func (e *Evaluator) diagnose(stage string, err error) error {
	var chain []*starlark.EvalError
	for cur := err; cur != nil; {
		var ee *starlark.EvalError
		if !errors.As(cur, &ee) {
			break
		}
		chain = append(chain, ee)
		cur = ee.Unwrap()
	}
	if len(chain) == 0 {
		var l diag.List
		if errors.As(err, &l) {
			return l
		}
		var d *diag.Diagnostic
		if errors.As(err, &d) {
			return d
		}
		return diag.New(stage, err.Error())
	}
	inner := chain[len(chain)-1]
	// A builtin that failed with diagnostics (e.g. a dependency's values
	// errors from ctx.deps.x.render()) keeps them; the stack shows where
	// the builtin was called.
	if cause := inner.Unwrap(); cause != nil {
		var l diag.List
		var one *diag.Diagnostic
		switch {
		case errors.As(cause, &l):
		case errors.As(cause, &one):
			l = diag.List{one}
		}
		if len(l) > 0 {
			var frames []diag.Frame
			for i := len(inner.CallStack) - 1; i >= 0; i-- {
				if fr := inner.CallStack[i]; !isBuiltinFrame(fr) {
					frames = append(frames, diag.Frame{Func: fr.Name, Location: e.Loc(fr.Pos)})
				}
			}
			out := make(diag.List, len(l))
			for i, d := range l {
				c := *d
				// Diagnostics from code on this thread already carry the
				// outer frames.
				if !hasFrames(d.Stack, frames) {
					c.Stack = append(append([]diag.Frame(nil), d.Stack...), frames...)
				}
				out[i] = &c
			}
			return out
		}
	}
	msg := inner.Msg
	// Builtin failures carry the innermost builtin's name.
	if n := len(inner.CallStack); n > 0 && isBuiltinFrame(inner.CallStack[n-1]) {
		if name := inner.CallStack[n-1].Name; name != "" && !strings.HasPrefix(msg, name+":") {
			msg = name + ": " + msg
		}
	}
	d := diag.New(stage, msg)
	// Frames, innermost first, across nested load() failures.
	// Loads run nested on the same thread, so an inner stack already
	// contains the outer frames: skip frames seen before.
	var frames []starlark.CallFrame
	seen := map[string]bool{}
	for c := len(chain) - 1; c >= 0; c-- {
		stack := chain[c].CallStack
		for i := len(stack) - 1; i >= 0; i-- {
			key := stack[i].Name + "@" + stack[i].Pos.String()
			if !isBuiltinFrame(stack[i]) && !seen[key] {
				seen[key] = true
				frames = append(frames, stack[i])
			}
		}
	}
	// Errors raised inside @std helpers are usually caused by their
	// arguments: point at the package's call and note the @std frame.
	if len(frames) > 1 && strings.HasPrefix(frames[0].Pos.Filename(), "@std//") {
		i := 0
		for i < len(frames) && strings.HasPrefix(frames[i].Pos.Filename(), "@std//") {
			i++
		}
		if i < len(frames) {
			d.Notes = append(d.Notes, fmt.Sprintf("raised in %s in %s", frames[0].Pos, frames[0].Name))
			frames = frames[i:]
		}
	}
	if len(frames) > 0 {
		d.Location, d.Excerpt = e.Locate(frames[0].Pos, d.Message)
		for _, fr := range frames[1:] {
			d.Stack = append(d.Stack, diag.Frame{Func: fr.Name, Location: e.Loc(fr.Pos)})
		}
	}
	switch {
	case strings.Contains(msg, "too many steps"):
		d.Hint = "the render exceeded its execution step budget (--max-steps)"
	}
	return d
}

var (
	unknownFieldRe = regexp.MustCompile(`unknown (?:field|key) "([^"]+)"`)
	// "name: want ...", `limits["cpu"]: invalid ...`
	pathRe = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_]*: )?([A-Za-z0-9_.\[\]"\-/]+): `)
	// "phase(...): wait must be one of ..."
	mustRe = regexp.MustCompile(`: ([A-Za-z_][A-Za-z0-9_]*) must (?:be|contain|not)`)
	lastRe = regexp.MustCompile(`(?:\["([^"]+)"\]|\.?([A-Za-z_][A-Za-z0-9_]*))(?:\[\d+\])*$`)
)

// offendingName extracts the field or key a message is about.
func offendingName(msg string) string {
	if m := unknownFieldRe.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	if m := mustRe.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	if m := pathRe.FindStringSubmatch(msg); m != nil {
		if l := lastRe.FindStringSubmatch(m[1]); l != nil {
			return l[1] + l[2]
		}
	}
	return ""
}

// findArg looks for a keyword argument or string dict key named name inside
// the call expression whose open parenthesis (or the dict literal whose
// open brace) is at pos.
func (e *Evaluator) findArg(pos syntax.Position, name string) (syntax.Position, int, bool) {
	f := e.parsed(pos.Filename())
	if f == nil {
		return syntax.Position{}, 0, false
	}
	var call syntax.Node
	at := func(p syntax.Position) bool { return p.Line == pos.Line && p.Col == pos.Col }
	syntax.Walk(f, func(n syntax.Node) bool {
		if call != nil {
			return false
		}
		switch x := n.(type) {
		case *syntax.CallExpr:
			if at(x.Lparen) {
				call = x
			}
		case *syntax.DictExpr:
			if at(x.Lbrace) {
				call = x
			}
		}
		return call == nil
	})
	if call == nil {
		return syntax.Position{}, 0, false
	}
	var found syntax.Position
	span := 0
	syntax.Walk(call, func(n syntax.Node) bool {
		if span > 0 {
			return false
		}
		switch x := n.(type) {
		case *syntax.CallExpr:
			for _, a := range x.Args {
				if b, ok := a.(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
					if id, ok := b.X.(*syntax.Ident); ok && id.Name == name {
						found, span = id.NamePos, len(name)
						return false
					}
				}
			}
		case *syntax.DictEntry:
			if lit, ok := x.Key.(*syntax.Literal); ok && lit.Token == syntax.STRING && lit.Value == name {
				found, span = lit.TokenPos, len(lit.Raw)
				return false
			}
		}
		return true
	})
	return found, span, span > 0
}

// hasFrames reports whether stack ends with frames.
func hasFrames(stack, frames []diag.Frame) bool {
	if len(frames) == 0 {
		return true
	}
	if len(stack) < len(frames) {
		return false
	}
	tail := stack[len(stack)-len(frames):]
	for i := range frames {
		if tail[i] != frames[i] {
			return false
		}
	}
	return true
}
