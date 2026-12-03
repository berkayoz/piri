package eval

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/schema"
)

// Schema loads a package's values schema and its validate() hook (nil if
// the package defines none). Packages without a schema accept any values.
// The result is cached per package.
func (e *Evaluator) Schema(s *Scope) (*schema.Schema, starlark.Value, error) {
	if s.schema != nil {
		if s.schema.loading {
			return nil, nil, fmt.Errorf("%s: schema load cycle", s.Label)
		}
		return s.schema.schema, s.schema.validate, s.schema.err
	}
	ent := &schemaEntry{loading: true}
	s.schema = ent
	ent.schema, ent.validate, ent.err = e.loadSchema(s)
	ent.loading = false
	return ent.schema, ent.validate, ent.err
}

func (e *Evaluator) loadSchema(s *Scope) (*schema.Schema, starlark.Value, error) {
	pkg := s.Package()
	file, err := SchemaFileOf(pkg)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %v", s.Label, err)
	}
	if file == "" {
		return schema.Open(), nil, nil
	}
	if strings.HasSuffix(file, ".json") {
		// docs/05: the JSON Schema is used directly; no validate() hook.
		data, err := pkg.ReadFile(file)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %v", s.Filename(file), err)
		}
		sch, err := schema.FromJSON(s.Filename(file), data)
		return sch, nil, err
	}
	globals, err := e.LoadModuleIn(s, file)
	if err != nil {
		return nil, nil, e.Diagnose("schema", err)
	}
	sv, ok := globals["schema"]
	if !ok {
		return nil, nil, fmt.Errorf("%s must define a global named `schema`", s.Filename(file))
	}
	sch, err := schema.FromStarlark(sv)
	if err != nil {
		return nil, nil, err
	}
	if err := e.recheckSchema(s, file, sch); err != nil {
		return nil, nil, e.Diagnose("schema", err)
	}
	var validateFn starlark.Value
	if v, ok := globals["validate"]; ok {
		if _, ok := v.(starlark.Callable); !ok {
			return nil, nil, fmt.Errorf("%s: validate must be a function", s.Filename(file))
		}
		validateFn = v
	}
	return sch, validateFn, nil
}

// SchemaFileOf returns a package's values schema file: spec.values.schema,
// else schema.star or values.schema.json if present (docs/03: exactly one).
// It returns "" for packages without a schema.
func SchemaFileOf(pkg *pkgsrc.Package) (string, error) {
	if f := pkg.Manifest.Spec.Values.Schema; f != "" {
		return f, nil
	}
	star, js := pkg.Exists("schema.star"), pkg.Exists("values.schema.json")
	switch {
	case star && js:
		return "", fmt.Errorf("both schema.star and values.schema.json exist; a package has exactly one values schema (set spec.values.schema to choose)")
	case star:
		return "schema.star", nil
	case js:
		return "values.schema.json", nil
	}
	return "", nil
}

// depSchema implements s.dep(alias) for the calling package.
func (e *Evaluator) depSchema(thread *starlark.Thread, alias string) (*schema.Schema, error) {
	s := e.callerScope(thread)
	dep := s.deps[alias]
	if dep == nil {
		return nil, fmt.Errorf("unknown dependency %q%s (declare it in piri.yaml)", alias, typed.Hint(alias, s.Node.Aliases))
	}
	if dep.Node.IsLibrary() {
		return nil, fmt.Errorf("%s (%s) is a library package; libraries have no values", alias, dep.Label)
	}
	sch, _, err := e.Schema(dep)
	if err != nil {
		return nil, fmt.Errorf("schema of dependency %s (%s): %w", alias, dep.Label, err)
	}
	return sch, nil
}

// crdType implements s.crd(groupversion, kind) for the calling package.
func (e *Evaluator) crdType(thread *starlark.Thread, gv, kind string) (*types.TypeDef, error) {
	s := e.callerScope(thread)
	mod := s.Types.Module(gv)
	if mod == nil {
		return nil, fmt.Errorf("no CRD visible to %s serves %s%s", s.Label, gv, typed.Hint(gv, s.Types.Modules()))
	}
	td := mod[kind]
	if td == nil {
		names := make([]string, 0, len(mod))
		for n := range mod {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("%s has no kind %q%s", gv, kind, typed.Hint(kind, names))
	}
	return td, nil
}
