// Package diag defines piri's structured diagnostics: every stage reports
// errors and warnings as Diagnostic values (docs/02-architecture.md#errors-and-diagnostics).
package diag

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Severity of a diagnostic.
type Severity string

const (
	Error   Severity = "error"
	Warning Severity = "warning"
)

// Location points into a source file. Line and Col are 1-based; Span is the
// number of columns to underline (0 means a single caret).
type Location struct {
	// Package is "name@version" for files of a dependency; empty for the
	// package being rendered.
	Package string `json:"package,omitempty"`
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Col     int    `json:"col,omitempty"`
	Span    int    `json:"span,omitempty"`
}

// IsZero reports whether the location is unset.
func (l Location) IsZero() bool { return l.File == "" }

func (l Location) String() string {
	pkg := ""
	if l.Package != "" {
		pkg = l.Package + " "
	}
	switch {
	case l.File == "":
		return ""
	case l.Line == 0:
		return pkg + l.File
	case l.Col == 0:
		return fmt.Sprintf("%s%s:%d", pkg, l.File, l.Line)
	}
	return fmt.Sprintf("%s%s:%d:%d", pkg, l.File, l.Line, l.Col)
}

// Frame is one outer call site ("called from ...").
type Frame struct {
	Func     string   `json:"func"`
	Location Location `json:"location"`
}

// Diagnostic is one error or warning.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	// Stage is the pipeline stage: package, profile, schema, values, types, eval, normalize, lint.
	Stage    string   `json:"stage"`
	Location Location `json:"location,omitzero"`
	Message  string   `json:"message"`
	Hint     string   `json:"hint,omitempty"`
	// Origin is where a value came from, when it isn't a source location
	// (e.g. "prod.yaml:3", "--set a=1"). It is printed after the message.
	Origin string `json:"origin,omitempty"`
	// Excerpt is the source line at Location, captured when the diagnostic is created.
	Excerpt string `json:"excerpt,omitempty"`
	// Stack lists the outer call sites, innermost first.
	Stack []Frame `json:"stack,omitempty"`
	// Notes add context, e.g. which lint case produced the diagnostic.
	Notes []string `json:"notes,omitempty"`
	// Cause is the error the diagnostic was made from, if any, so
	// errors.Is and errors.As see through it.
	Cause error `json:"-"`
}

// Unwrap returns the cause.
func (d *Diagnostic) Unwrap() error { return d.Cause }

// Error formats the diagnostic (it implements error so it can flow through
// ordinary error returns).
func (d *Diagnostic) Error() string { return d.Format() }

// Format renders the diagnostic in rustc style:
//
//	error[eval]: Container: unknown field "imagePullPolicyy"
//	  --> lib/deployment.star:22:9
//	   |
//	22 |         imagePullPolicyy = "IfNotPresent",
//	   |         ^^^^^^^^^^^^^^^^
//	   = hint: did you mean "imagePullPolicy"?
//	  called from main.star:31:20 in main
func (d *Diagnostic) Format() string {
	var sb strings.Builder
	sev := d.Severity
	if sev == "" {
		sev = Error
	}
	sb.WriteString(string(sev))
	if d.Stage != "" {
		fmt.Fprintf(&sb, "[%s]", d.Stage)
	}
	sb.WriteString(": ")
	sb.WriteString(d.Message)
	if d.Origin != "" {
		fmt.Fprintf(&sb, " (from %s)", d.Origin)
	}
	gutter := "  "
	if !d.Location.IsZero() {
		num := ""
		if d.Location.Line > 0 {
			num = strconv.Itoa(d.Location.Line)
		}
		pad := strings.Repeat(" ", max(len(num), 1))
		gutter = pad + " "
		fmt.Fprintf(&sb, "\n%s--> %s", pad, d.Location)
		if d.Excerpt != "" && d.Location.Line > 0 {
			line := strings.ReplaceAll(d.Excerpt, "\t", " ")
			fmt.Fprintf(&sb, "\n%s |\n%s | %s", pad, num, line)
			if c := d.Location.Col; c > 0 && c <= len(line)+1 {
				span := max(d.Location.Span, 1)
				span = min(span, max(len(line)-(c-1), 1))
				fmt.Fprintf(&sb, "\n%s | %s%s", pad, strings.Repeat(" ", c-1), strings.Repeat("^", span))
			}
		}
	}
	if d.Hint != "" {
		fmt.Fprintf(&sb, "\n%s= hint: %s", gutter, d.Hint)
	}
	for _, n := range d.Notes {
		fmt.Fprintf(&sb, "\n%s= note: %s", gutter, n)
	}
	for _, f := range d.Stack {
		fmt.Fprintf(&sb, "\n  called from %s", f.Location)
		if f.Func != "" {
			fmt.Fprintf(&sb, " in %s", f.Func)
		}
	}
	return sb.String()
}

// List is a set of diagnostics returned as one error.
type List []*Diagnostic

// Unwrap returns the diagnostics, for errors.Is and errors.As.
func (l List) Unwrap() []error {
	out := make([]error, len(l))
	for i, d := range l {
		out[i] = d
	}
	return out
}

func (l List) Error() string {
	parts := make([]string, len(l))
	for i, d := range l {
		parts[i] = d.Format()
	}
	return strings.Join(parts, "\n")
}

var didYouMean = regexp.MustCompile(` \(did you mean (?:"([^"]*)"|'([^']*)')\?\)`)

// SplitHint moves a trailing ` (did you mean "x"?)` (or 'x', as the type
// checker writes it) out of a message.
func SplitHint(msg string) (string, string) {
	m := didYouMean.FindStringSubmatch(msg)
	if m == nil {
		return msg, ""
	}
	loc := didYouMean.FindStringIndex(msg)
	return msg[:loc[0]] + msg[loc[1]:], "did you mean " + strconv.Quote(m[1]+m[2]) + "?"
}

// New returns an error diagnostic for stage with a plain message. A
// "did you mean" suffix in the message becomes the hint.
func New(stage, msg string) *Diagnostic {
	m, h := SplitHint(msg)
	return &Diagnostic{Severity: Error, Stage: stage, Message: m, Hint: h}
}

// Wrap converts err into diagnostics for stage. Errors that already are
// diagnostics keep their own stage and location.
func Wrap(stage string, err error) List {
	if err == nil {
		return nil
	}
	var l List
	if errors.As(err, &l) {
		return l
	}
	var d *Diagnostic
	if errors.As(err, &d) {
		return List{d}
	}
	d = New(stage, err.Error())
	d.Cause = err
	return List{d}
}

// ParsePos parses "file:line:col" (or "file:line") into a Location.
func ParsePos(s string) Location {
	parts := strings.Split(s, ":")
	loc := Location{File: s}
	if len(parts) >= 3 {
		l, err1 := strconv.Atoi(parts[len(parts)-2])
		c, err2 := strconv.Atoi(parts[len(parts)-1])
		if err1 == nil && err2 == nil {
			return Location{File: strings.Join(parts[:len(parts)-2], ":"), Line: l, Col: c}
		}
	}
	if len(parts) >= 2 {
		if l, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
			return Location{File: strings.Join(parts[:len(parts)-1], ":"), Line: l}
		}
	}
	return loc
}
