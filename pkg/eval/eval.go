// Package eval embeds go.starlark.net and runs piri package code in a
// hermetic sandbox: fixed dialect, confined load() resolution, step limits,
// and no I/O beyond ctx.files.
package eval

import (
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/stdlib"
)

// DefaultMaxSteps is the default execution-step budget per render.
// --max-steps may raise it to at most MaxStepsCap.
const (
	DefaultMaxSteps = 50_000_000
	MaxStepsCap     = 10 * DefaultMaxSteps
	// MaxLoadDepth bounds nested load() chains (docs/04 "Resource limits").
	MaxLoadDepth = 64
)

// FileOptions is the fixed piri dialect (docs/04-starlark-runtime.md#dialect).
var FileOptions = &syntax.FileOptions{
	Set:               true,
	While:             false,
	TopLevelControl:   true,
	GlobalReassign:    false,
	Recursion:         false,
	LoadBindsGlobally: false,
}

// Options configures an Evaluator.
type Options struct {
	Package  *pkgsrc.Package
	Profile  *profile.Profile
	MaxSteps uint64
	// Debug receives print() output; nil discards it.
	Debug io.Writer
}

// Evaluator evaluates one package. It is not safe for concurrent use.
type Evaluator struct {
	opts     Options
	conv     *typed.Converter
	thread   *starlark.Thread
	cache    map[string]*entry
	stack    []string
	predecl  starlark.StringDict
	pkgLabel string
	asts     map[string]*syntax.File
	dictPos  map[*starlark.Dict]syntax.Position
	// Warnings collects warn() calls.
	Warnings []*diag.Diagnostic
	// Debug receives print() output.
	Debug io.Writer
}

type entry struct {
	globals starlark.StringDict
	err     error
	loading bool
}

// New creates an Evaluator.
func New(opts Options) *Evaluator {
	if opts.MaxSteps == 0 {
		opts.MaxSteps = DefaultMaxSteps
	}
	m := opts.Package.Manifest
	e := &Evaluator{
		opts:     opts,
		conv:     typed.NewConverter(opts.Profile.Bundle),
		cache:    map[string]*entry{},
		asts:     map[string]*syntax.File{},
		dictPos:  map[*starlark.Dict]syntax.Position{},
		pkgLabel: m.Metadata.Name + "@" + m.Metadata.Version,
		Debug:    opts.Debug,
	}
	e.thread = &starlark.Thread{Name: e.pkgLabel, Load: e.load, Print: e.printer}
	e.thread.SetMaxExecutionSteps(opts.MaxSteps)
	e.predecl = e.universe()
	return e
}

// Converter returns the typed-object converter for the profile.
func (e *Evaluator) Converter() *typed.Converter { return e.conv }

// Thread returns the evaluation thread (shared step budget).
func (e *Evaluator) Thread() *starlark.Thread { return e.thread }

// Predeclared returns the universe names (for tests and docs).
func (e *Evaluator) Predeclared() []string {
	names := make([]string, 0, len(e.predecl))
	for k := range e.predecl {
		if k == posBuiltin {
			continue // internal (see dictpos.go)
		}
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// repo identifies where a file lives: "" for the package, "std" for @std.
func repoOf(filename string) string {
	if strings.HasPrefix(filename, "@std//") {
		return "std"
	}
	return ""
}

// LoadModule loads a package file (e.g. "main.star") and returns its globals.
func (e *Evaluator) LoadModule(file string) (starlark.StringDict, error) {
	return e.loadKey("//"+file, "")
}

func (e *Evaluator) load(thread *starlark.Thread, label string) (starlark.StringDict, error) {
	from := thread.CallFrame(0).Pos.Filename()
	key, err := e.resolve(label, from)
	if err != nil {
		return nil, err
	}
	return e.loadKey(key, from)
}

// resolve maps a load() label to a cache key:
// "//path.star" (package), "@std//name", or "@k8s//group/version".
func (e *Evaluator) resolve(label, from string) (string, error) {
	inSchema := from == e.schemaFile()
	switch {
	case strings.HasPrefix(label, "@k8s//"):
		return label, nil
	case strings.HasPrefix(label, "@std//"):
		name := strings.TrimSuffix(strings.TrimPrefix(label, "@std//"), ".star")
		if inSchema && name != "schema" {
			return "", fmt.Errorf("schema files may only load @std//schema and @k8s modules, not %s", label)
		}
		return "@std//" + name, nil
	case strings.HasPrefix(label, "@crd//"):
		return "", fmt.Errorf("%s: CRD types are not supported yet (planned for M1)", label)
	case strings.HasPrefix(label, "@"):
		repo := strings.TrimPrefix(label, "@")
		if i := strings.Index(repo, "//"); i >= 0 {
			repo = repo[:i]
		}
		for _, d := range e.opts.Package.Manifest.Spec.Dependencies {
			if d.Name == repo {
				return "", fmt.Errorf("%s: package dependencies are not supported yet (planned for M1)", label)
			}
		}
		var known []string
		for _, d := range e.opts.Package.Manifest.Spec.Dependencies {
			known = append(known, d.Name)
		}
		known = append(known, "k8s", "std")
		return "", fmt.Errorf("%s: unknown repository @%s%s (declare dependencies in piri.yaml)", label, repo, typed.Hint(repo, known))
	case strings.HasPrefix(label, "//"):
		if inSchema {
			return "", fmt.Errorf("schema files may only load @std//schema and @k8s modules, not %s", label)
		}
		rel := strings.TrimPrefix(label, "//")
		if !strings.HasSuffix(rel, ".star") {
			return "", fmt.Errorf("%s: package files must end in .star", label)
		}
		c, err := pkgsrc.Clean(rel)
		if err != nil {
			return "", fmt.Errorf("load(%q): %v", label, err)
		}
		if repoOf(from) == "std" {
			return "@std//" + strings.TrimSuffix(c, ".star"), nil
		}
		return "//" + c, nil
	default:
		return "", fmt.Errorf("load(%q): relative labels are not allowed; use \"//%s\" for package files", label, path.Clean(label))
	}
}

func (e *Evaluator) schemaFile() string {
	s := e.opts.Package.Manifest.Spec.Values.Schema
	if s == "" {
		return "schema.star"
	}
	return s
}

func (e *Evaluator) loadKey(key, from string) (starlark.StringDict, error) {
	if ent, ok := e.cache[key]; ok {
		if ent.loading {
			cycle := append(append([]string{}, e.stack[indexOf(e.stack, key):]...), key)
			return nil, fmt.Errorf("load cycle: %s", strings.Join(cycle, " -> "))
		}
		return ent.globals, ent.err
	}
	if len(e.stack) >= MaxLoadDepth {
		return nil, fmt.Errorf("load depth limit of %d exceeded: %s", MaxLoadDepth, strings.Join(append(e.stack[len(e.stack)-3:], key), " -> "))
	}
	ent := &entry{loading: true}
	e.cache[key] = ent
	e.stack = append(e.stack, key)
	ent.globals, ent.err = e.exec(key)
	e.stack = e.stack[:len(e.stack)-1]
	ent.loading = false
	return ent.globals, ent.err
}

func indexOf(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return 0
}

func (e *Evaluator) exec(key string) (starlark.StringDict, error) {
	switch {
	case strings.HasPrefix(key, "@k8s//"):
		return e.conv.Module(strings.TrimPrefix(key, "@k8s//"))
	case key == "@std//schema":
		return schema.Module(e.opts.Profile.Bundle), nil
	case key == "@std//lifecycle":
		return starlark.StringDict{"phase": starlark.NewBuiltin("phase", phaseBuiltin)}, nil
	case strings.HasPrefix(key, "@std//"):
		name := strings.TrimPrefix(key, "@std//")
		src, ok := stdlib.Source(name)
		if !ok {
			return nil, fmt.Errorf("unknown standard library module @std//%s%s", name, typed.Hint(name, append(stdlib.Names(), "schema", "lifecycle")))
		}
		return e.execSource("@std//"+name+".star", src)
	default:
		file := strings.TrimPrefix(key, "//")
		src, err := e.opts.Package.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("load //%s: %v", file, err)
		}
		return e.execSource(file, src)
	}
}

// execSource parses, rewrites (see posBuiltin), compiles and runs one file.
func (e *Evaluator) execSource(filename string, src any) (starlark.StringDict, error) {
	f, err := FileOptions.Parse(filename, src, 0)
	if err != nil {
		return nil, err
	}
	tagObjectDicts(f)
	prog, err := starlark.FileProgram(f, e.predecl.Has)
	if err != nil {
		return nil, err
	}
	g, err := prog.Init(e.thread, e.predecl)
	g.Freeze()
	return g, err
}

// Call invokes fn with the shared thread.
func (e *Evaluator) Call(fn starlark.Value, args ...starlark.Value) (starlark.Value, error) {
	return starlark.Call(e.thread, fn, starlark.Tuple(args), nil)
}

// FormatError converts an evaluation error into an eval-stage diagnostic.
func (e *Evaluator) FormatError(err error) error {
	if err == nil {
		return nil
	}
	return e.Diagnose("eval", err)
}

func isBuiltinFrame(fr starlark.CallFrame) bool {
	return !fr.Pos.IsValid() || fr.Pos.Filename() == "<builtin>"
}

// RequireFunc fetches a callable global from a module.
func RequireFunc(globals starlark.StringDict, file, name string) (starlark.Callable, error) {
	v, ok := globals[name]
	if !ok {
		return nil, fmt.Errorf("%s must define %s", file, name)
	}
	fn, ok := v.(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("%s: %s must be a function, got %s", file, name, v.Type())
	}
	return fn, nil
}
