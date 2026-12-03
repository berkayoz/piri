package eval

import (
	"fmt"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/startype"
)

// objectsNative is predeclared as __objects in @std files only. It gives
// @std//objects access to the object methods (get, copy, merge, to_dict)
// even when a CRD field of the same name shadows the method on the object
// (fields win over methods).
var objectsNative = &starlarkstruct.Module{Name: "__objects", Members: starlark.StringDict{
	"get": startype.Func("objects.get", "(o: Mapping[str, Any], key: str, default: Any = ..., /) -> Any", nil, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var o, key starlark.Value
		var dflt starlark.Value = starlark.None
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &o, &key, &dflt); err != nil {
			return nil, err
		}
		m, ok := o.(starlark.Mapping)
		if !ok {
			return nil, fmt.Errorf("%s: want an object or dict, got %s", b.Name(), o.Type())
		}
		v, found, err := m.Get(key)
		if err != nil {
			return nil, err
		}
		if !found || v == starlark.None {
			return dflt, nil
		}
		return v, nil
	}),
	"copy": startype.Func("objects.copy", "(o: Any, /) -> Any", nil, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var o starlark.Value
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &o); err != nil {
			return nil, err
		}
		return typed.DeepCopy(o), nil
	}),
	"to_dict": startype.Func("objects.to_dict", "(o: Any, /) -> dict[str, Any]", nil, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var o starlark.Value
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &o); err != nil {
			return nil, err
		}
		return typed.ToStarlarkDict(o)
	}),
	"merge": startype.Func("objects.merge", "(o: Mapping[str, Any], patch: Mapping[str, Any], /) -> None", nil, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var o, patch starlark.Value
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &o, &patch); err != nil {
			return nil, err
		}
		obj, ok := o.(*typed.Object)
		if !ok {
			return nil, fmt.Errorf("%s: want a typed object, got %s", b.Name(), o.Type())
		}
		return starlark.None, obj.Merge(patch)
	}),
}}
