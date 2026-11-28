package eval

import (
	"fmt"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/pkgsrc"
)

// Release identifies the release being rendered.
type Release struct {
	Name      string
	Namespace string
}

// NewCtx builds the frozen ctx value of the root package.
func (e *Evaluator) NewCtx(vals starlark.Value, rel Release) starlark.Value {
	return e.NewCtxIn(e.root, vals, rel)
}

// NewCtxIn builds the frozen ctx value passed to main(ctx) and notes(ctx)
// of a package. docs/04-starlark-runtime.md#ctx-reference lists the fields.
func (e *Evaluator) NewCtxIn(sc *Scope, vals starlark.Value, rel Release) starlark.Value {
	m := sc.Manifest()
	v := e.opts.Profile.Version
	str := func(s string) starlark.Value { return starlark.String(s) }
	ctx := starlarkstruct.FromStringDict(starlark.String("ctx"), starlark.StringDict{
		"values": vals,
		"release": starlarkstruct.FromStringDict(starlark.String("release"), starlark.StringDict{
			"name":      str(rel.Name),
			"namespace": str(rel.Namespace),
		}),
		"package": starlarkstruct.FromStringDict(starlark.String("package"), starlark.StringDict{
			"name":        str(m.Metadata.Name),
			"version":     str(m.Metadata.Version),
			"app_version": str(m.Spec.AppVersion),
		}),
		"kube": starlarkstruct.FromStringDict(starlark.String("kube"), starlark.StringDict{
			"version": starlarkstruct.FromStringDict(starlark.String("version"), starlark.StringDict{
				"major":  starlark.MakeUint64(v.Major()),
				"minor":  starlark.MakeUint64(v.Minor()),
				"patch":  starlark.MakeUint64(v.Patch()),
				"string": str(v.String()),
			}),
			"has": starlark.NewBuiltin("ctx.kube.has", e.kubeHas),
		}),
		"files": starlarkstruct.FromStringDict(starlark.String("files"), starlark.StringDict{
			"read":       starlark.NewBuiltin("ctx.files.read", filesRead(sc, false)),
			"read_bytes": starlark.NewBuiltin("ctx.files.read_bytes", filesRead(sc, true)),
			"glob":       starlark.NewBuiltin("ctx.files.glob", filesGlob(sc)),
		}),
		"deps": e.depsValue(sc, rel),
	})
	ctx.Freeze()
	return ctx
}

func (e *Evaluator) kubeHas(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var api string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &api); err != nil {
		return nil, err
	}
	if !strings.Contains(api, "/") && api != "v1" {
		return nil, fmt.Errorf("%s: want \"group/version\" or \"group/version/Kind\", got %q", b.Name(), api)
	}
	return starlark.Bool(e.opts.Profile.Has(api)), nil
}

const filesDir = "files/"

func filesPath(fn, p string) (string, error) {
	c, err := pkgsrc.Clean(p)
	if err != nil {
		return "", fmt.Errorf("%s: %v", fn, err)
	}
	if !strings.HasPrefix(c, filesDir) {
		return "", fmt.Errorf("%s: %q is outside the package's files/ directory", fn, p)
	}
	return c, nil
}

func filesRead(sc *Scope, asBytes bool) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var p string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &p); err != nil {
			return nil, err
		}
		c, err := filesPath(b.Name(), p)
		if err != nil {
			return nil, err
		}
		data, err := sc.Package().ReadFile(c)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		if asBytes {
			return starlark.Bytes(data), nil
		}
		return starlark.String(data), nil
	}
}

func filesGlob(sc *Scope) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return globFiles(sc, b, args, kwargs)
	}
}

func globFiles(sc *Scope, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &pattern); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(pattern, filesDir) {
		return nil, fmt.Errorf("%s: pattern %q must start with %q", b.Name(), pattern, filesDir)
	}
	matches, err := sc.Package().Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", b.Name(), err)
	}
	elems := make([]starlark.Value, len(matches))
	for i, m := range matches {
		elems[i] = starlark.String(m)
	}
	l := starlark.NewList(elems)
	l.Freeze()
	return l, nil
}

// depsValue builds ctx.deps: one member per dependency alias, with a
// render() function for application packages (docs/06 "Rendering
// dependencies").
func (e *Evaluator) depsValue(sc *Scope, rel Release) starlark.Value {
	members := starlark.StringDict{}
	for _, alias := range sc.Node.Aliases {
		dep := sc.deps[alias]
		name := "ctx.deps." + alias + ".render"
		members[alias] = starlarkstruct.FromStringDict(starlark.String("dependency"), starlark.StringDict{
			"render": starlark.NewBuiltin(name, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vals starlark.Value = starlark.None
				var relName starlark.Value = starlark.None
				if err := starlark.UnpackArgs(b.Name(), args, kwargs, "values?", &vals, "name?", &relName); err != nil {
					return nil, err
				}
				if dep.Node.IsLibrary() {
					return nil, fmt.Errorf("%s: %s is a library package; load() its functions instead (load(\"@%s//lib.star\", ...))", b.Name(), dep.Label, alias)
				}
				if e.DepRender == nil {
					return nil, fmt.Errorf("%s: dependencies can't be rendered here", b.Name())
				}
				depRel := Release{Name: rel.Name + "-" + alias, Namespace: rel.Namespace}
				switch n := relName.(type) {
				case starlark.NoneType:
				case starlark.String:
					if n == "" {
						return nil, fmt.Errorf("%s: name must not be empty", b.Name())
					}
					depRel.Name = string(n)
				default:
					return nil, fmt.Errorf("%s: name must be a string, got %s", b.Name(), relName.Type())
				}
				return e.DepRender(thread, dep, vals, depRel)
			}),
		})
	}
	return &depsStruct{scope: sc, members: members}
}

// depsStruct is ctx.deps. Unknown aliases get a hint.
type depsStruct struct {
	scope   *Scope
	members starlark.StringDict
}

func (d *depsStruct) String() string        { return "ctx.deps" }
func (d *depsStruct) Type() string          { return "deps" }
func (d *depsStruct) Freeze()               { d.members.Freeze() }
func (d *depsStruct) Truth() starlark.Bool  { return len(d.members) > 0 }
func (d *depsStruct) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: deps") }
func (d *depsStruct) AttrNames() []string   { return d.members.Keys() }
func (d *depsStruct) Attr(name string) (starlark.Value, error) {
	if v, ok := d.members[name]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("ctx.deps has no dependency %q%s (dependencies are declared in piri.yaml spec.dependencies)", name, typed.Hint(name, d.members.Keys()))
}
