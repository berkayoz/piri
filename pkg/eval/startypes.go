package eval

// Static types of the values piri gives package code: ctx and its parts,
// phases, dependency render results, and the universe modules.
//
// Every package file has two predeclared type names: Ctx, the type of the
// package's ctx (whose values field has the type of the package's values
// schema), and Values, the type of ctx.values. In @std and library files,
// which run with the ctx of whichever package calls them, Ctx is the
// general ctx type, whose values and deps are Any; every package's Ctx is
// assignable to it. Transforms and policy files have the ctx of
// ExternalCtx under the same name.

import (
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/startype"
)

// ctxTag marks the Ctx records of packages; testTag the T records.
type (
	ctxTag  struct{}
	testTag struct{}
)

// newTestType returns a T whose render takes values of type input.
func newTestType(input types.Type) *startype.Record {
	r := startype.NewRecord("T", "The test helper passed to test_* functions.", func(r *startype.Record) {
		env := startype.Env(RenderResultType)
		env["ValuesDict"] = types.WrapType("ValuesDict", input)
		r.Define("render", startype.NewFunction("t.render", "(values: ValuesDict | None = ..., name: str | None = ..., namespace: str | None = ..., kube_version: str | None = ..., api_versions: Collection[str] | None = ..., transforms: Sequence[Mapping[str, Any]] | None = ...) -> RenderResult", env,
			"Runs the full pure pipeline (values, evaluation, dependencies, transforms and normalize) and returns a RenderResult.",
			"values", "Values for the render, validated against the package schema.",
			"name", "Release name.",
			"namespace", "Release namespace.",
			"kube_version", "Kubernetes version of the profile.",
			"api_versions", "API versions the profile serves besides its own.",
			"transforms", "Transforms, in a Release file's `spec.transforms` shape."),
			"Renders the package (values, evaluation, dependencies, normalize), as piri render does.")
		r.Define("eq", startype.NewFunction("t.eq", "(a: Any, b: Any, msg: str = ...) -> None", nil, "Asserts `a == b`; on failure, prints a structural diff.", "msg", "Message on failure."), "Fails the test unless a == b.")
		r.Define("ne", startype.NewFunction("t.ne", "(a: Any, b: Any, msg: str = ...) -> None", nil, "Asserts `a != b`.", "msg", "Message on failure."), "Fails the test if a == b.")
		r.Define("true", startype.NewFunction("t.true", "(x: Any, msg: str = ...) -> None", nil, "Asserts x is true.", "msg", "Message on failure."), "Fails the test unless x is true.")
		r.Define("contains", startype.NewFunction("t.contains", "(container: Any, item: Any, msg: str = ...) -> None", nil, "Asserts `item in container`.", "msg", "Message on failure."), "Fails the test unless item is in container.")
		r.Define("fails", startype.NewFunction("t.fails", "(fn: Callable, substr: str, /) -> None", nil, "Asserts `fn()` fails with an error containing substr."), "Fails the test unless fn() fails with an error containing substr.")
		r.Define("snapshot", startype.NewFunction("t.snapshot", "(name: str, value: Any, /) -> None", nil, "Compares value against `tests/snapshots/<file>/<name>.yaml`."), "Compares value (canonical YAML) with a snapshot.")
		r.Define("policy", startype.NewFunction("t.policy", `(result: RenderResult, /) -> list[struct[{"rule": str, "level": str, "object": str, "message": str}]]`, env,
			"Runs policy on a render result and returns the violations, to assert the package passes PIRI rules."),
			"The policy violations of a t.render() result.")
		r.Define("package", PackageInfoType, "The package's metadata, from piri.yaml.")
	})
	r.Tag = testTag{}
	return r.Accept(func(t types.Type, _ types.Context) bool {
		o, ok := t.(*startype.Record)
		return ok && o.Tag == testTag{}
	})
}

// dependencyType returns the type of ctx.deps.<alias> for an application
// whose render takes values of type input.
func dependencyType(what string, input types.Type) *startype.Record {
	return startype.NewRecord("Dependency", "The application dependency "+what+".", func(r *startype.Record) {
		env := startype.Env(RenderResultType)
		env["ValuesDict"] = types.WrapType("ValuesDict", input)
		r.Define("render", startype.NewFunction("render", "(values: ValuesDict | None = ..., name: str | None = ...) -> RenderResult", env,
			"Renders the application dependency. The release name defaults to `<release>-<alias>`.",
			"values", "Values for the dependency, validated against its schema.",
			"name", "Release name of the dependency."),
			"Renders the dependency with values; its release is <release>-<alias> unless name is given.")
	})
}

var (
	ReleaseType = startype.NewRecord("Release", "The release being rendered.", func(r *startype.Record) {
		r.Define("name", types.Str, "The release name.")
		r.Define("namespace", types.Str, "The release namespace.")
	})
	PackageInfoType = startype.NewRecord("PackageInfo", "The package's metadata, from piri.yaml.", func(r *startype.Record) {
		r.Define("name", types.Str, "metadata.name of piri.yaml.")
		r.Define("version", types.Str, "metadata.version of piri.yaml.")
		r.Define("app_version", types.Str, `spec.appVersion of piri.yaml ("" if unset).`)
	})
	KubeVersionType = startype.NewRecord("KubeVersion", "The Kubernetes version of the kube profile.", func(r *startype.Record) {
		r.Define("major", types.Int, "The major version (1).")
		r.Define("minor", types.Int, "The minor version.")
		r.Define("patch", types.Int, "The patch version.")
		r.Define("string", types.Str, `The version as a string ("1.34.0").`)
	})
	KubeType = startype.NewRecord("Kube", "The target cluster, from the kube profile.", func(r *startype.Record) {
		r.Define("version", KubeVersionType, "The Kubernetes version.")
		r.Define("has", startype.Sig("(api: str, /) -> bool", nil),
			`ctx.kube.has("group/version") or ctx.kube.has("group/version/Kind"): whether the profile's cluster serves the API.`)
	})
	FilesType = startype.NewRecord("Files", "The package's files/ directory.", func(r *startype.Record) {
		r.Define("read", startype.Sig("(path: str, /) -> str", nil), "Reads a file under files/ as a string.")
		r.Define("read_bytes", startype.Sig("(path: str, /) -> bytes", nil), "Reads a file under files/ as bytes.")
		r.Define("glob", startype.Sig("(pattern: str, /) -> list[str]", nil), "The sorted paths under files/ matching a pattern.")
	})
	// PhaseType is the type of phase(...) values.
	PhaseType = startype.NewRecord("Phase", "A lifecycle phase, made by phase() of @std//lifecycle.", nil)
	// RenderResultType is the type of ctx.deps.<alias>.render() results.
	RenderResultType = startype.NewRecord("RenderResult", "The objects and phases of a rendered dependency.", func(r *startype.Record) {
		r.Define("notes", types.Str, "The dependency's notes(ctx), if it has one.")
		r.Define("objects", startype.Sig("() -> list[Any]", nil), "Copies of the objects of every phase.")
		r.Define("phases", startype.Sig(`() -> list[struct[{"name": str, "order": int, "when": list[str], "wait": str, "timeout": str, "cleanup": str, "on_failure": str, "objects": list[Any]}]]`, nil),
			"The phases with their options and copies of their objects.")
		r.Define("filter", startype.Sig("(fn: Callable, /) -> RenderResult", startype.Env(r)), "A result with the objects for which fn(obj) is true.")
		r.Define("map", startype.Sig("(fn: Callable, /) -> RenderResult", startype.Env(r)), "A result with each object replaced by fn(obj) (an object, a list of objects, or None).")
		r.Define("find", startype.Sig("(kind: str | None = ..., name: str | None = ..., namespace: str | None = ...) -> Any", nil), "A copy of the first object that matches, or None.")
	})
	// DependencyType is the type of ctx.deps.<alias> for an application
	// whose values aren't known; dependencyType has the alias's.
	DependencyType = dependencyType("a dependency", types.Mapping(types.Str, types.Any))

	// TestType is the type of the t argument of test functions; T in a
	// package's test files is a copy whose render takes the package's
	// values (scopeTypes.test).
	TestType = newTestType(types.Mapping(types.Str, types.Any))

	// LibraryDependencyType is the type of ctx.deps.<alias> for a library.
	LibraryDependencyType = startype.NewRecord("Library", "A library dependency: load() its files (@alias//lib.star).", nil)

	// GenericCtx is the type of ctx in @std and library files: the ctx of
	// any package.
	GenericCtx = startype.NewRecord("Ctx", "The render context of a package.", func(r *startype.Record) {
		defineCtx(r, types.Any, types.Any)
	}).Accept(func(t types.Type, _ types.Context) bool {
		r, ok := t.(*startype.Record)
		return ok && r.Tag == ctxTag{}
	})
)

func defineCtx(r *startype.Record, values, deps types.Type) {
	r.Define("values", values, "The validated, defaulted values (frozen).")
	r.Define("release", ReleaseType, "The release being rendered.")
	r.Define("package", PackageInfoType, "The package's metadata, from piri.yaml.")
	r.Define("kube", KubeType, "The target cluster, from the kube profile.")
	r.Define("files", FilesType, "Read-only access to files/.")
	r.Define("deps", deps, "The package's dependencies, by alias.")
}

// scopeTypes are the static types of one package scope.
type scopeTypes struct {
	once     sync.Once
	ctx      *startype.Record
	values   types.Type
	deps     *startype.Record
	depTypes map[string]*startype.Record
	test     *startype.Record
	predecl  starlark.StringDict
	testDecl starlark.StringDict
}

// typesOf returns the types of a package scope: Ctx, Values and the
// predeclared names of its files.
func (e *Evaluator) typesOf(s *Scope) *scopeTypes {
	st := s.types
	st.once.Do(func() {
		st.values = types.Any
		if !s.Node.IsLibrary() {
			if sch, _, err := e.Schema(s); err == nil && sch != nil {
				st.values = schema.ValuesTypeOf(sch)
			}
		}
		st.depTypes = map[string]*startype.Record{}
		for _, a := range s.Node.Aliases {
			dep := s.deps[a]
			switch {
			case dep.Node.IsLibrary():
				st.depTypes[a] = LibraryDependencyType
			default:
				var input types.Type = types.Mapping(types.Str, types.Any)
				if sch, _, err := e.Schema(dep); err == nil && sch != nil {
					input = schema.InputTypeOf(sch)
				}
				st.depTypes[a] = dependencyType(dep.Label, input)
			}
		}
		st.deps = startype.NewRecord("Deps", "The dependencies of "+s.Label+", by alias.", func(r *startype.Record) {
			for _, a := range s.Node.Aliases {
				r.Define(a, st.depTypes[a], "Dependency "+s.deps[a].Label+".")
			}
		})
		var input types.Type = types.Mapping(types.Str, types.Any)
		if !s.Node.IsLibrary() {
			if sch, _, err := e.Schema(s); err == nil && sch != nil {
				input = schema.InputTypeOf(sch)
			}
		}
		st.test = newTestType(input)
		st.ctx = startype.NewRecord("Ctx", "The render context of "+s.Label+".", func(r *startype.Record) {
			defineCtx(r, st.values, st.deps)
		})
		st.ctx.Tag = ctxTag{}
		st.predecl = withTypes(e.predecl, st.ctx, st.values)
		st.testDecl = withTypes(st.predecl, st.ctx, st.values)
		st.testDecl["T"] = starlark.NewTypeValue(types.WrapType("T", st.test))
	})
	return st
}

// predeclFor returns the predeclared names of a package file. Library
// files get the general Ctx. The schema file defines the values type, so
// while it runs, its Values is Any; once it has run, it is checked again
// with the real Values (recheckSchema).
func (e *Evaluator) predeclFor(s *Scope, file string) starlark.StringDict {
	if file == s.SchemaFile() {
		return e.schemaDecl
	}
	if s.Node.IsLibrary() && !IsTestFile(file) {
		return e.genericDecl
	}
	st := e.typesOf(s)
	if IsTestFile(file) {
		return st.testDecl
	}
	return st.predecl
}

// IsTestFile reports whether a package file is a test file
// (docs/10: tests/*_test.star), whose files also have the type name T.
func IsTestFile(file string) bool {
	return strings.HasPrefix(file, "tests/") && strings.HasSuffix(file, "_test.star") && !strings.Contains(file[len("tests/"):], "/")
}

// quantityTypeValue is the predeclared type name Quantity (the type of
// quantity.parse results), which modules can't export: quantity is a
// struct, and type expressions are plain names.
var quantityTypeValue = starlark.NewTypeValue(types.WrapType("Quantity", quantity.Type))

var renderResultTypeValue = starlark.NewTypeValue(types.WrapType("RenderResult", RenderResultType))

// withTypes adds the type names Ctx, Quantity, RenderResult and (if not
// nil) Values to predecl.
func withTypes(predecl starlark.StringDict, ctx, values types.Type) starlark.StringDict {
	out := make(starlark.StringDict, len(predecl)+3)
	for k, v := range predecl {
		out[k] = v
	}
	out["Ctx"] = starlark.NewTypeValue(types.WrapType("Ctx", ctx))
	out["Quantity"] = quantityTypeValue
	out["RenderResult"] = renderResultTypeValue
	if values != nil {
		out["Values"] = starlark.NewTypeValue(types.WrapType("Values", values))
	}
	return out
}

// recheckSchema checks the schema file of s again, with the values type
// its schema defines, so that validate(v: Values) is checked.
func (e *Evaluator) recheckSchema(s *Scope, file string, sch *schema.Schema) error {
	src, err := s.Package().ReadFile(file)
	if err != nil {
		return nil // reported when the file was loaded
	}
	f, err := FileOptions.Parse(s.Filename(file), src, 0)
	if err != nil {
		return nil
	}
	loader, ok := e.preload(f, s.Filename(file))
	if !ok {
		return nil
	}
	predecl := withTypes(e.genericDecl, GenericCtx, schema.ValuesTypeOf(sch))
	return e.check(f, predecl, loader)
}

// externalCtxType is the type of the ctx of transforms and policies:
// values of the root package, release and kube.
func (e *Evaluator) externalCtxType() *startype.Record {
	e.extCtxOnce.Do(func() {
		values := types.Type(types.Any)
		if e.root != nil && !e.root.Node.IsLibrary() {
			values = e.typesOf(e.root).values
		}
		e.extCtx = startype.NewRecord("Ctx", "The context of transforms and policy functions.", func(r *startype.Record) {
			r.Define("values", values, "The root package's validated, defaulted values (None if it has none).")
			r.Define("release", ReleaseType, "The release being rendered.")
			r.Define("kube", KubeType, "The target cluster, from the kube profile.")
		})
	})
	return e.extCtx
}

// StarlarkType reports the dependencies' type.
func (d *depsStruct) StarlarkType() types.Type { return d.types.deps }

// StarlarkType reports Phase.
func (p *Phase) StarlarkType() types.Type { return PhaseType }

var (
	_ starlark.TypedValue = (*depsStruct)(nil)
	_ starlark.TypedValue = (*Phase)(nil)
)

// structFunc is the predeclared struct: the struct() function, and the
// struct type constructor (struct[{"name": str}]).
type structFunc struct{ *starlark.Builtin }

func (structFunc) TypeConstructor() types.Constructor { return types.StructConstructor }

var _ starlark.TypeConstructorValue = structFunc{}
