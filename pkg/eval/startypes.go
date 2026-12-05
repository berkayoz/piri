package eval

// Static types of the values piri gives package code: ctx and its parts,
// phases, dependency render results, and the universe modules.
//
// Every package file has two predeclared type names: Ctx, the type of the
// package's ctx (whose values field has the type of the package's values
// schema), and Values, the type of ctx.values. In @std and library files,
// which run with the ctx of whichever package calls them, Ctx is the
// general ctx type, whose values and deps are Any; every package's Ctx is
// a subtype of it. Transforms and policy files have the ctx of
// ExternalCtx under the same name.
//
// The types are records (types.Record). Shared records are package
// variables; the records of a package scope (its Ctx, Values, Deps and
// T) are built once per scope.

import (
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/schema"
	"piri.dev/piri/pkg/startype"
)

func record(name, doc string, fields func(r *types.Record)) *types.Record {
	r := startype.NewRecord(name, doc)
	if fields != nil {
		fields(r)
	}
	return r
}

var (
	ReleaseType = record("Release", "The release being rendered.", func(r *types.Record) {
		startype.Field(r, "name", types.Str, "The release name.")
		startype.Field(r, "namespace", types.Str, "The release namespace.")
	})
	PackageInfoType = record("PackageInfo", "The package's metadata, from piri.yaml.", func(r *types.Record) {
		startype.Field(r, "name", types.Str, "metadata.name of piri.yaml.")
		startype.Field(r, "version", types.Str, "metadata.version of piri.yaml.")
		startype.Field(r, "app_version", types.Str, `spec.appVersion of piri.yaml ("" if unset).`)
	})
	KubeVersionType = record("KubeVersion", "The Kubernetes version of the kube profile.", func(r *types.Record) {
		startype.Field(r, "major", types.Int, "The major version (1).")
		startype.Field(r, "minor", types.Int, "The minor version.")
		startype.Field(r, "patch", types.Int, "The patch version.")
		startype.Field(r, "string", types.Str, `The version as a string ("1.34.0").`)
	})
	KubeType = record("Kube", "The target cluster, from the kube profile.", func(r *types.Record) {
		startype.Field(r, "version", KubeVersionType, "The Kubernetes version.")
		startype.Method(r, "has", startype.NewFunction("has", "(api: str, /) -> bool", nil,
			`Reports whether the profile's cluster serves an API: ctx.kube.has("group/version") or ctx.kube.has("group/version/Kind").`), "")
	})
	FilesType = record("Files", "The package's files/ directory.", func(r *types.Record) {
		startype.Method(r, "read", startype.NewFunction("read", "(path: str, /) -> str", nil, "Reads a file under files/ as a string."), "")
		startype.Method(r, "read_bytes", startype.NewFunction("read_bytes", "(path: str, /) -> bytes", nil, "Reads a file under files/ as bytes."), "")
		startype.Method(r, "glob", startype.NewFunction("glob", "(pattern: str, /) -> list[str]", nil, "The sorted paths under files/ matching a pattern."), "")
	})
	// PhaseType is the type of phase(...) values.
	PhaseType = record("Phase", "A lifecycle phase, made by phase() of @std//lifecycle.", nil)

	// PhaseInfoType is the type of the phases of a RenderResult.
	PhaseInfoType = record("PhaseInfo", "A phase of a rendered dependency, with its options and copies of its objects.", func(r *types.Record) {
		startype.Field(r, "name", types.Str, "The phase name.")
		startype.Field(r, "order", types.Int, "The phase order.")
		startype.Field(r, "when", types.List(types.Str), "The operations the phase runs on.")
		startype.Field(r, "wait", types.Str, "What the phase waits for.")
		startype.Field(r, "timeout", types.Str, "The phase timeout.")
		startype.Field(r, "cleanup", types.Str, "When the phase's objects are deleted.")
		startype.Field(r, "on_failure", types.Str, "What happens when the phase fails.")
		startype.Field(r, "objects", types.List(types.Any), "Copies of the phase's objects.")
	})
	// PolicyViolationType is the type of t.policy results.
	PolicyViolationType = record("PolicyViolation", "A policy violation of a rendered object.", func(r *types.Record) {
		startype.Field(r, "rule", types.Str, "The rule.")
		startype.Field(r, "level", types.Str, "The level: error or warning.")
		startype.Field(r, "object", types.Str, "The object.")
		startype.Field(r, "message", types.Str, "The message.")
	})

	// RenderResultType is the type of ctx.deps.<alias>.render() results.
	RenderResultType = func() *types.Record {
		r := startype.NewRecord("RenderResult", "The objects and phases of a rendered dependency.")
		env := startype.Env(r, PhaseInfoType)
		startype.Field(r, "notes", types.Str, "The dependency's notes(ctx), if it has one.")
		startype.Method(r, "objects", startype.NewFunction("objects", "() -> list[Any]", nil, "Copies of the objects of every phase."), "")
		startype.Method(r, "phases", startype.NewFunction("phases", "() -> list[PhaseInfo]", env, "The phases with their options and copies of their objects."), "")
		startype.Method(r, "filter", startype.NewFunction("filter", "(fn: Callable, /) -> RenderResult", env, "A result with the objects for which fn(obj) is true."), "")
		startype.Method(r, "map", startype.NewFunction("map", "(fn: Callable, /) -> RenderResult", env, "A result with each object replaced by fn(obj) (an object, a list of objects, or None)."), "")
		startype.Method(r, "find", startype.NewFunction("find", "(kind: str | None = ..., name: str | None = ..., namespace: str | None = ...) -> Any", nil, "A copy of the first object that matches, or None."), "")
		return r
	}()

	// TestType is the type of the t argument of test functions; T in a
	// package's test files is a subtype whose render takes the package's
	// values (scopeTypes.test).
	TestType = newTestType(nil, nil)

	// DependencyType is the type of ctx.deps.<alias> for an application
	// whose values aren't known; dependencyType has the alias's.
	DependencyType = dependencyType("Dependency", "a dependency", nil)

	// LibraryDependencyType is the type of ctx.deps.<alias> for a library.
	LibraryDependencyType = record("Library", "A library dependency: load() its files (@alias//lib.star).", nil)

	// GenericCtx is the type of ctx in @std and library files: the ctx of
	// any package.
	GenericCtx = record("Ctx", "The render context of a package.", func(r *types.Record) {
		defineCtx(r, types.Any, types.Any)
	})
)

// newTestType returns a T whose render takes values for the package
// whose values root schema is sch (nil: any mapping). super is the
// generic T, of which it is a subtype.
func newTestType(sch *schema.Schema, super *types.Record) *types.Record {
	r := startype.NewRecord("T", "The test helper passed to test_* functions.")
	if super != nil {
		r.SetSupertypes(super)
	}
	env := startype.Env(RenderResultType, PolicyViolationType)
	env["ValuesInput"] = types.WrapType("ValuesInput", schema.RenderValuesType(sch))
	startype.Method(r, "render", startype.NewFunction("render", "(values: ValuesInput = ..., name: str | None = ..., namespace: str | None = ..., kube_version: str | None = ..., api_versions: Collection[str] | None = ..., transforms: Sequence[Mapping[str, Any]] | None = ...) -> RenderResult", env,
		"Runs the full pure pipeline (values, evaluation, dependencies, transforms and normalize) and returns a RenderResult.",
		"values", "Values for the render, validated against the package schema.",
		"name", "Release name.",
		"namespace", "Release namespace.",
		"kube_version", "Kubernetes version of the profile.",
		"api_versions", "API versions the profile serves besides its own.",
		"transforms", "Transforms, in a Release file's `spec.transforms` shape."), "")
	if super != nil {
		return r // the rest is inherited
	}
	startype.Method(r, "eq", startype.NewFunction("eq", "(a: Any, b: Any, msg: str = ...) -> None", nil, "Asserts `a == b`; on failure, prints a structural diff.", "msg", "Message on failure."), "")
	startype.Method(r, "ne", startype.NewFunction("ne", "(a: Any, b: Any, msg: str = ...) -> None", nil, "Asserts `a != b`.", "msg", "Message on failure."), "")
	startype.Method(r, "true", startype.NewFunction("true", "(x: Any, msg: str = ...) -> None", nil, "Asserts x is true.", "msg", "Message on failure."), "")
	startype.Method(r, "contains", startype.NewFunction("contains", "(container: Any, item: Any, msg: str = ...) -> None", nil, "Asserts `item in container`.", "msg", "Message on failure."), "")
	startype.Method(r, "fails", startype.NewFunction("fails", "(fn: Callable, substr: str, /) -> None", nil, "Asserts `fn()` fails with an error containing substr."), "")
	startype.Method(r, "snapshot", startype.NewFunction("snapshot", "(name: str, value: Any, /) -> None", nil, "Compares value (canonical YAML) with `tests/snapshots/<file>/<name>.yaml`."), "")
	startype.Method(r, "policy", startype.NewFunction("policy", "(result: RenderResult, /) -> list[PolicyViolation]", env,
		"Runs policy on a render result and returns the violations, to assert the package passes PIRI rules."), "")
	startype.Field(r, "package", PackageInfoType, "The package's metadata, from piri.yaml.")
	return r
}

// dependencyType returns the type of ctx.deps.<alias> for an application
// whose values root schema is sch (nil if unknown), named name.
func dependencyType(name, what string, sch *schema.Schema) *types.Record {
	r := startype.NewRecord(name, "The application dependency "+what+".")
	env := startype.Env(RenderResultType)
	env["ValuesInput"] = types.WrapType("ValuesInput", schema.RenderValuesType(sch))
	startype.Method(r, "render", startype.NewFunction("render", "(values: ValuesInput = ..., name: str | None = ...) -> RenderResult", env,
		"Renders the application dependency with values; its release is `<release>-<alias>` unless name is given.",
		"values", "Values for the dependency, validated against its schema.",
		"name", "Release name of the dependency."), "")
	return r
}

func defineCtx(r *types.Record, values, deps types.Type) {
	startype.Field(r, "values", values, "The validated, defaulted values (frozen).")
	startype.Field(r, "release", ReleaseType, "The release being rendered.")
	startype.Field(r, "package", PackageInfoType, "The package's metadata, from piri.yaml.")
	startype.Field(r, "kube", KubeType, "The target cluster, from the kube profile.")
	startype.Field(r, "files", FilesType, "Read-only access to files/.")
	startype.Field(r, "deps", deps, "The package's dependencies, by alias.")
}

// scopeTypes are the static types of one package scope.
type scopeTypes struct {
	once     sync.Once
	ctx      *types.Record
	values   types.Type
	deps     *types.Record
	depTypes map[string]*types.Record
	test     *types.Record
	predecl  starlark.StringDict
	testDecl starlark.StringDict
}

// typesOf returns the types of a package scope: Ctx, Values and the
// predeclared names of its files.
func (e *Evaluator) typesOf(s *Scope) *scopeTypes {
	st := s.types
	st.once.Do(func() {
		st.values = types.Any
		var sch *schema.Schema
		if !s.Node.IsLibrary() {
			if x, _, err := e.Schema(s); err == nil && x != nil {
				sch = x
				st.values = schema.ValuesTypeOf(sch)
			}
		}
		st.depTypes = map[string]*types.Record{}
		st.deps = startype.NewRecord("Deps", "The dependencies of "+s.Label+", by alias.")
		for _, a := range s.Node.Aliases {
			dep := s.deps[a]
			switch {
			case dep.Node.IsLibrary():
				st.depTypes[a] = LibraryDependencyType
			default:
				var depSch *schema.Schema
				if x, _, err := e.Schema(dep); err == nil {
					depSch = x
				}
				st.depTypes[a] = dependencyType(typeName(a)+"Dependency", dep.Label, depSch)
			}
			startype.Field(st.deps, a, st.depTypes[a], "Dependency "+dep.Label+".")
		}
		st.test = newTestType(sch, TestType)
		st.ctx = startype.NewRecord("Ctx", "The render context of "+s.Label+".", GenericCtx)
		startype.Field(st.ctx, "values", st.values, "The validated, defaulted values (frozen).")
		startype.Field(st.ctx, "deps", st.deps, "The package's dependencies, by alias.")
		st.predecl = withTypes(e.predecl, st.ctx, st.values)
		st.testDecl = withTypes(st.predecl, st.ctx, st.values)
		st.testDecl["T"] = starlark.NewTypeValue(types.WrapType("T", st.test))
	})
	return st
}

// ScopeTypes are the static types of a package scope, for tools that
// describe them (piri starlark-host).
type ScopeTypes struct {
	Ctx, Deps, Test *types.Record
	// Values is the type of ctx.values: a record, or Any.
	Values types.Type
	// Dependencies are the types of ctx.deps.<alias>, by alias.
	Dependencies map[string]*types.Record
}

// TypesOf returns the static types of a package scope.
func (e *Evaluator) TypesOf(s *Scope) ScopeTypes {
	st := e.typesOf(s)
	return ScopeTypes{Ctx: st.ctx, Deps: st.deps, Test: st.test, Values: st.values, Dependencies: st.depTypes}
}

// typeName turns an alias such as "cert-manager" into a type name
// prefix, CertManager.
func typeName(alias string) string {
	var sb strings.Builder
	upper := true
	for _, r := range alias {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			if upper && r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
			}
			upper = false
			sb.WriteRune(r)
		default:
			upper = true
		}
	}
	return sb.String()
}

// File roles, for PredeclaredFor.
const (
	RolePackage = "package" // files of an application, other than below
	RoleTest    = "test"    // tests/*_test.star
	RoleSchema  = "schema"  // the schema file
	RoleLibrary = "library" // files of a library, other than tests
)

// PredeclaredFor returns the names predeclared in the files of scope s
// that have the given role, as they are checked: the schema file sees
// the values type its schema defines (see recheckSchema). s nil means
// @std files.
func (e *Evaluator) PredeclaredFor(s *Scope, role string) starlark.StringDict {
	if s == nil {
		return e.stdDecl
	}
	switch role {
	case RoleSchema:
		if !s.Node.IsLibrary() {
			if sch, _, err := e.Schema(s); err == nil && sch != nil {
				return withTypes(e.genericDecl, GenericCtx, schema.ValuesTypeOf(sch))
			}
		}
		return e.schemaDecl
	case RoleLibrary:
		return e.genericDecl
	case RoleTest:
		return e.typesOf(s).testDecl
	}
	return e.typesOf(s).predecl
}

// TestType returns T, the type of the t argument of the tests of the
// root package.
func (e *Evaluator) TestType() types.Type {
	if e.root == nil {
		return TestType
	}
	return e.typesOf(e.root).test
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
		out["Values"] = starlark.NewTypeValue(schema.ValuesConstructor(values))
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
func (e *Evaluator) externalCtxType() *types.Record {
	e.extCtxOnce.Do(func() {
		values := types.Type(types.Any)
		if e.root != nil && !e.root.Node.IsLibrary() {
			values = e.typesOf(e.root).values
		}
		e.extCtx = record("Ctx", "The context of transforms and policy functions.", func(r *types.Record) {
			startype.Field(r, "values", values, "The root package's validated, defaulted values (None if it has none).")
			startype.Field(r, "release", ReleaseType, "The release being rendered.")
			startype.Field(r, "kube", KubeType, "The target cluster, from the kube profile.")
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
