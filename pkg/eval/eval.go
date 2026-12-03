// Package eval embeds go.starlark.net and runs piri package code in a
// hermetic sandbox: fixed dialect, confined load() resolution, step limits,
// and no I/O beyond ctx.files.
package eval

import (
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/k8s/crd"
	"piri.dev/piri/pkg/k8s/profile"
	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/startype"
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

// FileOptions is the fixed piri dialect (docs/04-starlark-runtime.md#dialect),
// with static types: type annotations are checked before a file runs
// (typecheck.go), calls and fields are checked in unannotated code too
// (CheckUntypedCalls), and calls to annotated functions are checked at
// run time.
var FileOptions = &syntax.FileOptions{
	Set:               true,
	While:             false,
	TopLevelControl:   true,
	GlobalReassign:    false,
	Recursion:         false,
	LoadBindsGlobally: false,
	TypeSyntax:        true,
	StaticTypeCheck:   true,
	DynamicTypeCheck:  true,
	CheckUntypedCalls: true,
}

// compileOptions compile a file that was already checked statically: its
// type annotations are kept for dynamic checks.
var compileOptions = func() *syntax.FileOptions {
	o := *FileOptions
	o.StaticTypeCheck, o.CheckUntypedCalls = false, false
	return &o
}()

// untypedOptions compile a file whose loads failed, so that running it
// reports the load error as before (see execSource).
var untypedOptions = func() *syntax.FileOptions {
	o := *compileOptions
	o.DynamicTypeCheck = false
	return &o
}()

// Options configures an Evaluator.
type Options struct {
	// Root is the package tree to evaluate. When nil, Package is used as a
	// tree without dependencies.
	Root     *resolve.Node
	Package  *pkgsrc.Package
	Profile  *profile.Profile
	MaxSteps uint64
	// Debug receives print() output; nil discards it.
	Debug io.Writer
	// CRDs are the CRD types of an evaluator without a package (Root and
	// Package nil), which only runs external files (AddExternal).
	CRDs *crd.Set
}

// Evaluator evaluates a package tree on one thread, so the step budget and
// cancellation cover dependencies too. Each package has its own Scope:
// its own files, load() namespace, dependencies and @crd types. It is not
// safe for concurrent use.
type Evaluator struct {
	opts    Options
	conv    *typed.Converter
	thread  *starlark.Thread
	cache   map[string]*entry
	stack   []string
	predecl starlark.StringDict
	stdDecl starlark.StringDict
	// genericDecl is predecl with the general Ctx type (startypes.go);
	// schemaDecl adds Values = Any for schema files.
	genericDecl starlark.StringDict
	schemaDecl  starlark.StringDict
	extCtxOnce  sync.Once
	extCtx      *startype.Record
	root        *Scope
	scopes      map[string]*Scope // by node path
	asts        map[string]*syntax.File
	dictPos     map[*starlark.Dict]syntax.Position
	// CRDs holds every CRD type in the tree (for Normalize).
	CRDs *crd.Set
	// DepRender renders an application dependency for ctx.deps.<alias>.render().
	// pkg/render sets it.
	DepRender DepRenderFunc
	// Warnings collects warn() calls.
	Warnings []*diag.Diagnostic
	// Debug receives print() output.
	Debug io.Writer
}

// DepRenderFunc renders dependency dep for a parent release. values is the
// argument passed to render() (None when omitted).
type DepRenderFunc func(thread *starlark.Thread, dep *Scope, values starlark.Value, rel Release) (starlark.Value, error)

// Scope is one package of the tree as the evaluator sees it.
type Scope struct {
	Node *resolve.Node
	// Label is "name@version".
	Label string
	// CRDs are the package's own CRDs (crds.install and crds.typesOnly).
	CRDs []*crd.CRD
	// Types are the CRD types visible to the package: its own and its
	// direct dependencies' (docs/04 "@crd").
	Types *crd.Set
	// prefix turns package-relative paths into Starlark file names:
	// "" for the root ("main.star"), "@redis//" for dependencies.
	prefix string
	own    *crd.Set
	deps   map[string]*Scope
	schema *schemaEntry
	// ext holds the files of an external scope (AddExternal).
	ext *external
	// types are the static types of the scope (startypes.go).
	types *scopeTypes
}

type schemaEntry struct {
	schema   *schema.Schema
	validate starlark.Value
	err      error
	loading  bool
}

// Package returns the scope's package (nil for external scopes).
func (s *Scope) Package() *pkgsrc.Package { return s.Node.Pkg }

// Manifest returns the scope's manifest.
func (s *Scope) Manifest() *manifest.Manifest { return s.Node.Pkg.Manifest }

// IsRoot reports whether this is the package being rendered.
func (s *Scope) IsRoot() bool { return s.ext == nil && s.Node.Parent == nil }

// Alias is the name the parent uses for this package ("" for the root).
func (s *Scope) Alias() string { return s.Node.Alias }

// Dep returns the dependency with the given alias, or nil.
func (s *Scope) Dep(alias string) *Scope { return s.deps[alias] }

// Filename is the Starlark file name of a package-relative path.
func (s *Scope) Filename(file string) string { return s.prefix + file }

// SchemaFile is the package's values schema file.
func (s *Scope) SchemaFile() string {
	if f := s.Manifest().Spec.Values.Schema; f != "" {
		return f
	}
	return "schema.star"
}

type entry struct {
	globals starlark.StringDict
	err     error
	loading bool
}

// New creates an Evaluator. It reads the CRDs of every package in the tree.
func New(opts Options) (*Evaluator, error) {
	if opts.MaxSteps == 0 {
		opts.MaxSteps = DefaultMaxSteps
	}
	if opts.Root == nil && opts.Package != nil {
		opts.Root = &resolve.Node{Pkg: opts.Package, Deps: map[string]*resolve.Node{}}
	}
	e := &Evaluator{
		opts:    opts,
		conv:    typed.NewConverter(opts.Profile.Bundle),
		cache:   map[string]*entry{},
		scopes:  map[string]*Scope{},
		asts:    map[string]*syntax.File{},
		dictPos: map[*starlark.Dict]syntax.Position{},
		CRDs:    crd.NewSet(),
		Debug:   opts.Debug,
	}
	e.conv.DictPos = e.DictPos
	name := "external"
	if opts.Root != nil {
		if err := e.buildScopes(); err != nil {
			return nil, err
		}
		name = e.root.Label
	} else if opts.CRDs != nil {
		e.CRDs = opts.CRDs
	}
	e.thread = &starlark.Thread{Name: name, Load: e.load, Print: e.printer}
	e.thread.SetMaxExecutionSteps(opts.MaxSteps)
	e.predecl = e.universe()
	e.genericDecl = withTypes(e.predecl, GenericCtx, nil)
	e.schemaDecl = withTypes(e.predecl, GenericCtx, types.Any)
	e.stdDecl = starlark.StringDict{"__objects": objectsNative}
	for k, v := range e.genericDecl {
		e.stdDecl[k] = v
	}
	return e, nil
}

func (e *Evaluator) buildScopes() error {
	err := e.opts.Root.Walk(func(n *resolve.Node) error {
		s := &Scope{Node: n, Label: n.Label(), deps: map[string]*Scope{}, Types: crd.NewSet(), own: crd.NewSet(), types: &scopeTypes{}}
		if n.Path != "" {
			s.prefix = "@" + n.Path + "//"
		}
		crds, err := crd.Load(n.Pkg)
		if err != nil {
			return fmt.Errorf("%s: %v", s.Label, err)
		}
		s.CRDs = crds
		if err := s.own.Add(s.Label, crds); err != nil {
			return err
		}
		if err := s.Types.AddSet(s.own); err != nil {
			return err
		}
		e.scopes[n.Path] = s
		if n.Parent == nil {
			e.root = s
		} else {
			e.scopes[n.Parent.Path].deps[n.Alias] = s
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Visible types: own plus direct dependencies'. The tree-wide set
	// drives Normalize. Sets share type definitions, so an object built
	// with a dependency's constructor converts like one built locally.
	return e.opts.Root.Walk(func(n *resolve.Node) error {
		s := e.scopes[n.Path]
		if err := e.CRDs.AddSet(s.own); err != nil {
			return err
		}
		for _, a := range n.Aliases {
			if err := s.Types.AddSet(s.deps[a].own); err != nil {
				return fmt.Errorf("%s: CRD types of dependency %s: %v", s.Label, a, err)
			}
		}
		return nil
	})
}

// Root returns the scope of the package being rendered.
func (e *Evaluator) Root() *Scope { return e.root }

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

// ScopeOf maps a Starlark file name to its package scope and the
// package-relative path. @std files have no scope.
func (e *Evaluator) ScopeOf(filename string) (*Scope, string) {
	if strings.HasPrefix(filename, "@std//") || filename == "<builtin>" || filename == "" {
		return nil, ""
	}
	if strings.HasPrefix(filename, "@") {
		i := strings.Index(filename, "//")
		if i < 0 {
			return nil, ""
		}
		return e.scopes[filename[1:i]], filename[i+2:]
	}
	return e.root, filename
}

// callerScope returns the scope of the innermost package frame.
func (e *Evaluator) callerScope(thread *starlark.Thread) *Scope {
	for d := 0; d < thread.CallStackDepth(); d++ {
		if s, _ := e.ScopeOf(thread.CallFrame(d).Pos.Filename()); s != nil {
			return s
		}
	}
	return e.root
}

// LoadModule loads a root package file (e.g. "main.star") and returns its globals.
func (e *Evaluator) LoadModule(file string) (starlark.StringDict, error) {
	return e.LoadModuleIn(e.root, file)
}

// LoadModuleIn loads a file of a package scope.
func (e *Evaluator) LoadModuleIn(s *Scope, file string) (starlark.StringDict, error) {
	return e.loadKey(s.Filename(file), "")
}

func (e *Evaluator) load(thread *starlark.Thread, label string) (starlark.StringDict, error) {
	from := thread.CallFrame(0).Pos.Filename()
	key, err := e.resolve(label, from)
	if err != nil {
		return nil, err
	}
	return e.loadKey(key, from)
}

const schemaOnly = "schema files may only load @std//schema, @k8s, @crd, library dependencies and dependency schemas"

// resolve maps a load() label to a cache key: a package file name
// ("lib/x.star", "@redis//lib/x.star"), "@std//name", "@k8s//group/version"
// or "@crd//group/version#<scope path>".
func (e *Evaluator) resolve(label, from string) (string, error) {
	scope, rel := e.ScopeOf(from)
	inSchema := scope != nil && scope.ext == nil && rel == scope.SchemaFile()
	switch {
	case strings.HasPrefix(label, "@k8s//"):
		return label, nil
	case strings.HasPrefix(label, "@std//"):
		name := strings.TrimSuffix(strings.TrimPrefix(label, "@std//"), ".star")
		if inSchema && name != "schema" {
			return "", fmt.Errorf("%s, not %s", schemaOnly, label)
		}
		return "@std//" + name, nil
	case strings.HasPrefix(label, "@crd//"):
		if scope == nil {
			return "", fmt.Errorf("%s: the standard library cannot load CRD types", label)
		}
		gv := strings.TrimPrefix(label, "@crd//")
		if scope.Types.Module(gv) == nil {
			msg := fmt.Sprintf("%s: no CRD in spec.crds.install or spec.crds.typesOnly of %s or its direct dependencies serves %s", label, scope.Label, gv)
			if mods := scope.Types.Modules(); len(mods) > 0 {
				msg += typed.Hint(gv, mods)
			} else {
				msg += " (the package declares no CRDs)"
			}
			return "", errors.New(msg)
		}
		return "@crd//" + gv + "#" + scope.Node.Path, nil
	case strings.HasPrefix(label, "@"):
		if scope == nil {
			return "", fmt.Errorf("%s: the standard library cannot load dependencies", label)
		}
		repo, file := strings.TrimPrefix(label, "@"), "lib.star"
		if i := strings.Index(repo, "//"); i >= 0 {
			repo, file = repo[:i], repo[i+2:]
		}
		dep := scope.deps[repo]
		if dep == nil {
			known := append(append([]string{}, scope.Node.Aliases...), "k8s", "crd", "std")
			return "", fmt.Errorf("%s: unknown repository @%s%s (declare dependencies in piri.yaml)", label, repo, typed.Hint(repo, known))
		}
		c, err := cleanStar(label, file)
		if err != nil {
			return "", err
		}
		if inSchema && !dep.Node.IsLibrary() && c != dep.SchemaFile() {
			return "", fmt.Errorf("%s, not %s (application dependencies expose only their schema file, @%s//%s)", schemaOnly, label, repo, dep.SchemaFile())
		}
		if !dep.Package().Exists(c) {
			if file == "lib.star" && !strings.Contains(label, "//") {
				return "", fmt.Errorf("%s: dependency %s has no lib.star (the @%s shorthand loads @%s//lib.star)", label, dep.Label, repo, repo)
			}
			return "", fmt.Errorf("%s: dependency %s has no file %s", label, dep.Label, c)
		}
		return dep.Filename(c), nil
	case strings.HasPrefix(label, "//"):
		if inSchema {
			return "", fmt.Errorf("%s, not %s", schemaOnly, label)
		}
		c, err := cleanStar(label, strings.TrimPrefix(label, "//"))
		if err != nil {
			return "", err
		}
		if scope == nil {
			return "@std//" + strings.TrimSuffix(c, ".star"), nil
		}
		return scope.Filename(c), nil
	default:
		return "", fmt.Errorf("load(%q): relative labels are not allowed; use \"//%s\" for package files", label, path.Clean(label))
	}
}

func cleanStar(label, rel string) (string, error) {
	if !strings.HasSuffix(rel, ".star") {
		return "", fmt.Errorf("%s: package files must end in .star", label)
	}
	c, err := pkgsrc.Clean(rel)
	if err != nil {
		return "", fmt.Errorf("load(%q): %v", label, err)
	}
	return c, nil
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
	case strings.HasPrefix(key, "@crd//"):
		gv, path, _ := strings.Cut(strings.TrimPrefix(key, "@crd//"), "#")
		return e.conv.Constructors(e.scopes[path].Types.Module(gv)), nil
	case key == "@std//schema":
		return schema.Module(e.opts.Profile.Bundle, schema.Hooks{Dep: e.depSchema, CRD: e.crdType}), nil
	case key == "@std//lifecycle":
		return starlark.StringDict{"phase": phaseFunc, "Phase": phaseTypeValue}, nil
	case strings.HasPrefix(key, "@std//"):
		name := strings.TrimPrefix(key, "@std//")
		src, ok := stdlib.Source(name)
		if !ok {
			return nil, fmt.Errorf("unknown standard library module @std//%s%s", name, typed.Hint(name, append(stdlib.Names(), "schema", "lifecycle")))
		}
		return e.execSource("@std//"+name+".star", src, e.stdDecl)
	default:
		scope, file := e.ScopeOf(key)
		if scope == nil {
			return nil, fmt.Errorf("load %s: unknown package", key)
		}
		if scope.ext != nil {
			src, ok := scope.ext.files[file]
			if !ok {
				return nil, fmt.Errorf("load //%s: no such file next to %s", file, scope.ext.display(scope.ext.main))
			}
			var values types.Type
			if e.root != nil && !e.root.Node.IsLibrary() {
				values = e.typesOf(e.root).values
			}
			return e.execSource(key, src, withTypes(scope.ext.predecl, e.externalCtxType(), values))
		}
		src, err := scope.Package().ReadFile(file)
		if err != nil {
			if scope.IsRoot() {
				return nil, fmt.Errorf("load //%s: %v", file, err)
			}
			return nil, fmt.Errorf("load %s: %v", key, err)
		}
		return e.execSource(key, src, e.predeclFor(scope, file))
	}
}

// execSource parses, checks, rewrites (see posBuiltin), compiles and runs
// one file.
//
// The modules a file loads run first, so that loaded symbols have static
// types. The file is checked on its own syntax tree, and compiled from a
// second parse with the posBuiltin rewrite, which would hide the types of
// the rewritten dict literals from the checker. When a load fails, the
// file is compiled without types, and running it reports the failure at
// the load statement, as it would without types.
func (e *Evaluator) execSource(filename string, src any, predecl starlark.StringDict) (starlark.StringDict, error) {
	f, err := FileOptions.Parse(filename, src, 0)
	if err != nil {
		return nil, err
	}
	loader, ok := e.preload(f, filename)
	opts := untypedOptions
	if ok {
		if err := e.check(f, predecl, loader); err != nil {
			return nil, err
		}
		opts = compileOptions
	}
	f, err = opts.Parse(filename, src, 0)
	if err != nil {
		return nil, err
	}
	tagObjectDicts(f)
	prog, err := starlark.FileProgramLoader(f, predecl, loader)
	if err != nil {
		return nil, err
	}
	g, err := prog.Init(e.thread, predecl)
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
