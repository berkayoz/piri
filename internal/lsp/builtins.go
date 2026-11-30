package lsp

import (
	"sort"
	"strings"

	"go.starlark.net/starlark"

	"piri.dev/piri/pkg/schema"
)

// Static docs for the names piri predeclares and its native modules
// (docs/04 "Universe additions", "ctx reference"; docs/05; docs/07).

func fn(name, sig, doc string, kw ...string) *funcT {
	f := &funcT{name: name, sig: sig, doc: doc}
	for i := 0; i+1 < len(kw); i += 2 {
		f.params = append(f.params, param{name: kw[i], doc: kw[i+1]})
	}
	return f
}

func mod(name, doc string, fns ...*funcT) *structT {
	s := &structT{name: name, doc: doc}
	for _, f := range fns {
		s.members = append(s.members, &member{name: strings.TrimPrefix(f.name, name+"."), t: f})
	}
	return s
}

var (
	stringT = &basicT{name: "string"}
	intT    = &basicT{name: "int"}
	boolT   = &basicT{name: "bool"}
	listT   = &basicT{name: "list"}
	dictT   = &basicT{name: "dict"}
	bytesT  = &basicT{name: "bytes"}
)

// universe returns the predeclared names of package files.
func universe() map[string]typ {
	u := map[string]typ{
		"struct": fn("struct", "struct(**kwargs)", "Immutable record (from `starlarkstruct`). Fields are read with `x.field`."),
		"json": mod("json", "JSON encoding (from `starlarkjson`).",
			fn("json.encode", "json.encode(x)", "Returns the JSON encoding of x."),
			fn("json.decode", "json.decode(s, default = unbound)", "Decodes a JSON string."),
			fn("json.indent", "json.indent(s, prefix = \"\", indent = \"\\t\")", "Re-indents a JSON string."),
			fn("json.encode_indent", "json.encode_indent(x, prefix = \"\", indent = \"\\t\")", "Encodes x as indented JSON."),
		),
		"yaml": mod("yaml", "Canonical YAML (sorted keys).",
			fn("yaml.encode", "yaml.encode(x)", "Encodes x as canonical YAML (sorted keys)."),
			fn("yaml.decode", "yaml.decode(s)", "Decodes a single YAML document."),
			fn("yaml.decode_all", "yaml.decode_all(s)", "Decodes a multi-document YAML stream into a list."),
		),
		"base64": mod("base64", "Base64 encoding.",
			fn("base64.encode", "base64.encode(s, url = False)", "Standard base64 encoding; `url = True` for the URL-safe alphabet.", "url", "Use the URL-safe alphabet."),
			fn("base64.decode", "base64.decode(s, url = False)", "Decodes base64; `url = True` for the URL-safe alphabet.", "url", "Use the URL-safe alphabet."),
		),
		"hash": mod("hash", "Hex digests, for checksums and name suffixes.",
			fn("hash.sha256", "hash.sha256(s)", "Hex SHA-256 digest of s."),
			fn("hash.fnv32", "hash.fnv32(s)", "Hex FNV-1a 32-bit hash of s."),
		),
		"semver": mod("semver", "Semantic version handling.",
			fn("semver.parse", "semver.parse(s)", "Parses a semantic version into a struct with major, minor, patch, prerelease and metadata."),
			fn("semver.compare", "semver.compare(a, b)", "Returns -1, 0 or 1."),
			fn("semver.matches", "semver.matches(v, constraint)", "Reports whether version v satisfies constraint (e.g. `\">=1.2, <2\"`)."),
		),
		"quantity": mod("quantity", "Kubernetes resource quantities.",
			fn("quantity.parse", "quantity.parse(s)", "Parses a Kubernetes quantity (`\"500m\"`, `\"1Gi\"`). The result supports arithmetic and comparison."),
		),
		"duration": mod("duration", "Go-style durations.",
			fn("duration.parse", "duration.parse(s)", "Parses a Go-style duration (`\"1h30m\"`) into seconds."),
		),
		"warn":  fn("warn", "warn(msg)", "Adds a render warning. It is shown, but doesn't fail the render."),
		"fail":  fn("fail", "fail(*args, sep = \" \")", "Aborts the render with an error and a stack trace."),
		"print": fn("print", "print(*args, sep = \" \")", "Prints to stderr, only with `--debug`, prefixed `[pkg@ver file:line]`."),
	}
	for _, name := range starlark.Universe.Keys() {
		if _, ok := u[name]; ok {
			continue
		}
		switch name {
		case "True", "False", "None":
			u[name] = &basicT{name: "constant"}
		default:
			u[name] = fn(name, name+"(...)", "Starlark built-in function `"+name+"`.")
		}
	}
	return u
}

var keywords = []string{"and", "break", "continue", "def", "elif", "else", "for", "if", "in", "lambda", "load", "not", "or", "pass", "return"}

// Native @std modules.

var commonSchemaKw = []string{
	"default", "Default value. It is validated against the schema when schema.star loads.",
	"optional", "`True`: the value may be absent (None). Exclusive with `default`.",
	"doc", "Description, shown by `piri show values`, in exported JSON Schema and in editors.",
	"deprecated", "Deprecation message; setting the value warns.",
	"sensitive", "`True`: the value is a secret. Rendering warns when it flows into a ConfigMap or an annotation.",
	"examples", "List of example values.",
}

func schemaFn(name, sig, doc string, kw ...string) *funcT {
	return fn("s."+name, sig, doc, append(kw, commonSchemaKw...)...)
}

// schemaDSL is the `s` struct of @std//schema.
func schemaDSL() *structT {
	formats := "`" + strings.Join(schema.Formats(), "`, `") + "`"
	s := mod("s", "The values schema DSL (docs/05 \"Schema DSL\").",
		schemaFn("string", "s.string(min_len = None, max_len = None, pattern = None, format = None, **common)", "A string.",
			"min_len", "Minimum length in characters.", "max_len", "Maximum length in characters.",
			"pattern", "RE2 regular expression the whole value must match.", "format", "A named format: "+formats+"."),
		schemaFn("int", "s.int(minimum = None, maximum = None, **common)", "An integer.", "minimum", "Smallest allowed value.", "maximum", "Largest allowed value."),
		schemaFn("number", "s.number(minimum = None, maximum = None, **common)", "A number (int or float).", "minimum", "Smallest allowed value.", "maximum", "Largest allowed value."),
		schemaFn("bool", "s.bool(**common)", "A boolean."),
		schemaFn("enum", "s.enum(*values, **common)", "One of the given scalar values."),
		schemaFn("list", "s.list(item, min_items = None, max_items = None, unique = False, **common)", "A list. Values files replace lists, they never concatenate.",
			"min_items", "Minimum number of items.", "max_items", "Maximum number of items.", "unique", "`True`: items must be distinct."),
		schemaFn("map", "s.map(value, **common)", "A map with free-form string keys and values of one schema."),
		schemaFn("object", "s.object(**fields, additional = False, **common)", "An object with named fields. Keyword arguments whose value is a schema are fields; the rest are options. Closed by default: unknown keys are errors.",
			"additional", "`True`: keys that aren't fields are accepted."),
		schemaFn("one_of", "s.one_of(*schemas, **common)", "A value matching one of the schemas."),
		schemaFn("any", "s.any(**common)", "Any value. An escape hatch: it isn't validated, and `piri lint` warns."),
		schemaFn("k8s", "s.k8s(groupversion, type, **common)", "A Kubernetes type, e.g. `s.k8s(\"core/v1\", \"ResourceRequirements\")`. In `ctx.values` the value is a plain dict."),
		schemaFn("crd", "s.crd(groupversion, kind, **common)", "A CRD kind visible to the package (its own CRDs and its direct dependencies')."),
		schemaFn("dep", "s.dep(alias, **common)", "The values schema of an application dependency. Its `default` overrides the dependency's own defaults."),
		fn("s.error", "s.error(path, message)", "A validation error for `validate()` to return. path is a values path such as `\".ingress.host\"`."),
	)
	return s
}

func lifecycleModule() map[string]typ {
	return map[string]typ{
		"phase": fn("phase", "phase(name, objects, order = 0, when = None, wait = \"ready\", timeout = None, cleanup = \"never\", on_failure = \"abort\")",
			"A named, ordered group of objects with lifecycle semantics. Phases replace Helm hooks (docs/07 \"Lifecycle phases\").",
			"name", "Phase name.",
			"objects", "Objects in the phase.",
			"order", "Phases run in ascending order. Built-ins: `crds` = -100, `main` = 0. Ties are broken by name.",
			"when", "Operations in which the phase runs: `install`, `upgrade`, `rollback`, `uninstall`. Default `[\"install\", \"upgrade\", \"rollback\"]`.",
			"wait", "`\"ready\"` (default), `\"complete\"` (Jobs succeeded) or `\"none\"`.",
			"timeout", "Per-phase wait timeout (a duration); default: the release's `apply.timeout`.",
			"cleanup", "When the objects are deleted: `\"never\"` (default), `\"on_success\"`, `\"always\"`, `\"before_next\"`.",
			"on_failure", "`\"abort\"` (default) or `\"continue\"`, which records a warning and proceeds."),
	}
}

// ctxType builds ctx for a package scope (nil scope: transforms and
// policies, which have no files or deps).
func (a *analysis) ctxType(sc *scopeInfo) *structT {
	var values typ
	if sc != nil && sc.schema != nil {
		values = &valT{s: sc.schema, scope: sc}
	}
	ctx := &structT{name: "ctx", doc: "The render context: frozen, pure inputs of the render (docs/04 \"ctx reference\")."}
	add := func(s *structT, name, doc string, t typ) {
		s.members = append(s.members, &member{name: name, doc: doc, t: t})
	}
	add(ctx, "values", "Validated, defaulted values (docs/05). Attribute access (`v.image.tag`); `.get(key, default)`; `.to_dict()`.", values)
	rel := &structT{name: "ctx.release", doc: "The release being rendered."}
	add(rel, "name", "Release name.", stringT)
	add(rel, "namespace", "Release namespace.", stringT)
	add(ctx, "release", rel.doc, rel)
	ver := &structT{name: "ctx.kube.version", doc: "Kubernetes version of the kube profile."}
	for _, f := range []string{"major", "minor", "patch"} {
		add(ver, f, "Version "+f+" number.", intT)
	}
	add(ver, "string", "The full version, e.g. `\"1.37.0\"`.", stringT)
	kube := &structT{name: "ctx.kube", doc: "The target cluster, from the kube profile."}
	add(kube, "version", ver.doc, ver)
	add(kube, "has", "", fn("ctx.kube.has", "ctx.kube.has(api)", "Reports whether the profile serves an API: `\"group/version\"` or `\"group/version/Kind\"`, e.g. `ctx.kube.has(\"monitoring.coreos.com/v1/ServiceMonitor\")`."))
	add(ctx, "kube", kube.doc, kube)
	if sc == nil {
		ctx.doc = "The context of transforms and policy functions: values, release and kube (docs/06)."
		return ctx
	}
	pkg := &structT{name: "ctx.package", doc: "The package, from piri.yaml."}
	add(pkg, "name", "metadata.name of piri.yaml.", stringT)
	add(pkg, "version", "metadata.version of piri.yaml.", stringT)
	add(pkg, "app_version", "spec.appVersion of piri.yaml.", stringT)
	add(ctx, "package", pkg.doc, pkg)
	files := mod("ctx.files", "The package's files/ directory.",
		fn("ctx.files.read", "ctx.files.read(path)", "Reads a file under `files/` as a string. Other paths are an error."),
		fn("ctx.files.read_bytes", "ctx.files.read_bytes(path)", "Reads a file under `files/` as bytes."),
		fn("ctx.files.glob", "ctx.files.glob(pattern)", "Sorted list of the paths under `files/` matching pattern."),
	)
	files.members[0].t.(*funcT).ret = stringT
	files.members[1].t.(*funcT).ret = bytesT
	files.members[2].t.(*funcT).ret = listT
	add(ctx, "files", files.doc, files)
	deps := &structT{name: "ctx.deps", doc: "The package's dependencies, by alias (piri.yaml spec.dependencies)."}
	for _, alias := range sc.aliases {
		dep := sc.deps[alias]
		d := &structT{name: "ctx.deps." + alias, doc: "Dependency `" + alias + "` (" + dep.label + ")."}
		if !dep.library {
			render := fn("ctx.deps."+alias+".render", "ctx.deps."+alias+".render(values = {}, name = None)",
				"Renders the application dependency (docs/06 \"Rendering dependencies\"). The release name defaults to `<release>-"+alias+"`.",
				"values", "Values for the dependency, validated against its schema.",
				"name", "Release name of the dependency.")
			if dep.schema != nil {
				render.params[0].t = &valT{s: dep.schema, scope: dep}
			}
			add(d, "render", "", render)
		} else {
			d.doc += " A library: load() its files (`@" + alias + "//lib.star`)."
		}
		add(deps, alias, d.doc, d)
	}
	add(ctx, "deps", deps.doc, deps)
	return ctx
}

// testType is t, the argument of test functions (docs/10 "t API").
func (a *analysis) testType(sc *scopeInfo) *structT {
	render := fn("t.render", "t.render(values = {}, name = None, namespace = None, kube_version = None, api_versions = None, transforms = None)",
		"Runs the full pure pipeline (values, evaluation, dependencies, transforms and normalize) and returns a RenderResult.",
		"values", "Values for the render, validated against the package schema.",
		"name", "Release name.",
		"namespace", "Release namespace.",
		"kube_version", "Kubernetes version of the profile.",
		"api_versions", "API versions the profile serves besides its own.",
		"transforms", "Transforms, in a Release file's `spec.transforms` shape.")
	if sc != nil && sc.schema != nil {
		render.params[0].t = &valT{s: sc.schema, scope: sc}
	}
	t := mod("t", "The test API (docs/10 \"t API\").",
		render,
		fn("t.eq", "t.eq(a, b, msg = None)", "Asserts `a == b`; on failure, prints a structural diff.", "a", "", "b", "", "msg", "Message on failure."),
		fn("t.ne", "t.ne(a, b, msg = None)", "Asserts `a != b`.", "a", "", "b", "", "msg", "Message on failure."),
		fn("t.true", "t.true(x, msg = None)", "Asserts x is true.", "x", "", "msg", "Message on failure."),
		fn("t.contains", "t.contains(container, item, msg = None)", "Asserts `item in container`.", "container", "", "item", "", "msg", "Message on failure."),
		fn("t.fails", "t.fails(fn, substring)", "Asserts `fn()` fails with an error containing substring."),
		fn("t.snapshot", "t.snapshot(name, value)", "Compares value against `tests/snapshots/<file>/<name>.yaml`."),
		fn("t.policy", "t.policy(res)", "Runs policy on a render result and returns the violations, to assert the package passes PIRI rules."),
	)
	pkg := &structT{name: "t.package", doc: "Package metadata, from piri.yaml."}
	for _, m := range [][2]string{{"name", "metadata.name"}, {"version", "metadata.version"}, {"app_version", "spec.appVersion"}} {
		pkg.members = append(pkg.members, &member{name: m[0], doc: m[1] + " of piri.yaml.", t: stringT})
	}
	t.members = append(t.members, &member{name: "package", doc: pkg.doc, t: pkg})
	return t
}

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
