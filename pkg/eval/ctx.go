package eval

import (
	"fmt"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"piri.dev/piri/pkg/pkgsrc"
)

// Release identifies the release being rendered.
type Release struct {
	Name      string
	Namespace string
}

// NewCtx builds the frozen ctx value passed to main(ctx) and notes(ctx).
// docs/04-starlark-runtime.md#ctx-reference lists the fields.
func (e *Evaluator) NewCtx(vals starlark.Value, rel Release) starlark.Value {
	m := e.opts.Package.Manifest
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
			"read":       starlark.NewBuiltin("ctx.files.read", e.filesRead(false)),
			"read_bytes": starlark.NewBuiltin("ctx.files.read_bytes", e.filesRead(true)),
			"glob":       starlark.NewBuiltin("ctx.files.glob", e.filesGlob),
		}),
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

func (e *Evaluator) filesRead(asBytes bool) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var p string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &p); err != nil {
			return nil, err
		}
		c, err := filesPath(b.Name(), p)
		if err != nil {
			return nil, err
		}
		data, err := e.opts.Package.ReadFile(c)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		if asBytes {
			return starlark.Bytes(data), nil
		}
		return starlark.String(data), nil
	}
}

func (e *Evaluator) filesGlob(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &pattern); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(pattern, filesDir) {
		return nil, fmt.Errorf("%s: pattern %q must start with %q", b.Name(), pattern, filesDir)
	}
	matches, err := e.opts.Package.Glob(pattern)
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
