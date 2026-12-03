package eval

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/k8s/quantity"
	"time"

	"github.com/Masterminds/semver/v3"
	"go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/typed"
	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/startype"
)

// Universe returns the names predeclared in every piri Starlark file, in
// addition to the Starlark built-ins. Adding a name here widens the sandbox:
// see docs/11-security.md#sandbox-guarantees. eval_test.go pins this list.
func (e *Evaluator) universe() starlark.StringDict {
	return starlark.StringDict{
		"struct":   structFunc{startype.Func("struct", "(**kwargs: Any) -> struct", nil, starlarkstruct.Make)},
		"json":     jsonModule,
		"yaml":     yamlModule,
		"base64":   base64Module,
		"hash":     hashModule,
		"semver":   semverModule,
		"duration": durationModule,
		"quantity": quantity.Module,
		"warn":     startype.Func("warn", "(msg: str, /) -> None", nil, e.warnBuiltin),
		posBuiltin: starlark.NewBuiltin(posBuiltin, e.atBuiltin),
	}
}

// signatures are the static types of the members of the universe modules.
var signatures = map[string]string{
	"json.encode":        "(x: Any, /) -> str",
	"json.encode_indent": "(x: Any, /, *, prefix: str = ..., indent: str = ...) -> str",
	"json.decode":        "(x: str, /, default: Any = ...) -> Any",
	"json.indent":        "(str: str, /, *, prefix: str = ..., indent: str = ...) -> str",
	"yaml.encode":        "(x: Any, /) -> str",
	"yaml.decode":        "(s: str, /) -> Any",
	"yaml.decode_all":    "(s: str, /) -> list[Any]",
	"base64.encode":      "(s: str | bytes, url: bool = ...) -> str",
	"base64.decode":      "(s: str, url: bool = ...) -> str",
	"hash.sha256":        "(s: str | bytes, /) -> str",
	"hash.fnv32":         "(s: str | bytes, /) -> str",
	"semver.parse":       "(s: str, /) -> Version",
	"semver.compare":     "(a: str, b: str, /) -> int",
	"semver.matches":     "(version: str, constraint: str, /) -> bool",
	"duration.parse":     "(s: str, /) -> int | float",
}

// VersionType is the type of semver.parse results.
var VersionType = startype.NewRecord("Version", "A semantic version (semver.parse).", func(r *startype.Record) {
	r.Define("major", types.Int, "The major version.")
	r.Define("minor", types.Int, "The minor version.")
	r.Define("patch", types.Int, "The patch version.")
	r.Define("prerelease", types.Str, `The pre-release suffix ("" if none).`)
	r.Define("string", types.Str, "The version as a string.")
})

var sigEnv = startype.Env(VersionType)

// jsonModule is go.starlark.net/lib/json with static types.
var jsonModule = func() *starlarkstruct.Module {
	m := &starlarkstruct.Module{Name: "json", Members: starlark.StringDict{}}
	for k, v := range json.Module.Members {
		m.Members[k] = startype.Typed(v.(*starlark.Builtin), signatures["json."+k], sigEnv)
	}
	return m
}()

func module(name string, fns map[string]func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)) *starlarkstruct.Module {
	m := &starlarkstruct.Module{Name: name, Members: starlark.StringDict{}}
	for k, fn := range fns {
		sig, ok := signatures[name+"."+k]
		if !ok {
			panic("no signature for " + name + "." + k)
		}
		m.Members[k] = startype.Func(name+"."+k, sig, sigEnv, fn)
	}
	return m
}

var yamlModule = module("yaml", map[string]func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error){
	"encode": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var x starlark.Value
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &x); err != nil {
			return nil, err
		}
		p, err := typed.ToPlain(x)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		out, err := canon.YAML(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		return starlark.String(out), nil
	},
	"decode": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
			return nil, err
		}
		docs, err := canon.DecodeYAML([]byte(s))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		if len(docs) != 1 {
			return nil, fmt.Errorf("%s: want exactly one document, got %d (use yaml.decode_all)", b.Name(), len(docs))
		}
		return typed.FromPlain(docs[0])
	},
	"decode_all": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
			return nil, err
		}
		docs, err := canon.DecodeYAML([]byte(s))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		return typed.FromPlain(docs)
	},
})

var base64Module = module("base64", map[string]func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error){
	"encode": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s starlark.Value
		url := false
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, "s", &s, "url?", &url); err != nil {
			return nil, err
		}
		var data []byte
		switch x := s.(type) {
		case starlark.String:
			data = []byte(x)
		case starlark.Bytes:
			data = []byte(x)
		default:
			return nil, fmt.Errorf("%s: want string or bytes, got %s", b.Name(), s.Type())
		}
		enc := base64.StdEncoding
		if url {
			enc = base64.URLEncoding
		}
		return starlark.String(enc.EncodeToString(data)), nil
	},
	"decode": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s string
		url := false
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, "s", &s, "url?", &url); err != nil {
			return nil, err
		}
		enc := base64.StdEncoding
		if url {
			enc = base64.URLEncoding
		}
		out, err := enc.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		return starlark.String(out), nil
	},
})

func hashInput(b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) ([]byte, error) {
	var s starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
		return nil, err
	}
	switch x := s.(type) {
	case starlark.String:
		return []byte(x), nil
	case starlark.Bytes:
		return []byte(x), nil
	}
	return nil, fmt.Errorf("%s: want string or bytes, got %s (use yaml.encode or json.encode first)", b.Name(), s.Type())
}

var hashModule = module("hash", map[string]func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error){
	"sha256": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		data, err := hashInput(b, args, kwargs)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		return starlark.String(hex.EncodeToString(sum[:])), nil
	},
	"fnv32": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		data, err := hashInput(b, args, kwargs)
		if err != nil {
			return nil, err
		}
		h := fnv.New32a()
		h.Write(data)
		return starlark.String(fmt.Sprintf("%08x", h.Sum32())), nil
	},
})

func semverStruct(v *semver.Version) starlark.Value {
	return startype.NewRecordValue(VersionType, "semver", starlark.StringDict{
		"major":      starlark.MakeUint64(v.Major()),
		"minor":      starlark.MakeUint64(v.Minor()),
		"patch":      starlark.MakeUint64(v.Patch()),
		"prerelease": starlark.String(v.Prerelease()),
		"string":     starlark.String(v.String()),
	}, nil)
}

var semverModule = module("semver", map[string]func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error){
	"parse": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
			return nil, err
		}
		v, err := semver.NewVersion(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %v", b.Name(), s, err)
		}
		return semverStruct(v), nil
	},
	"compare": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var x, y string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &x, &y); err != nil {
			return nil, err
		}
		vx, err := semver.NewVersion(x)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %v", b.Name(), x, err)
		}
		vy, err := semver.NewVersion(y)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %v", b.Name(), y, err)
		}
		return starlark.MakeInt(vx.Compare(vy)), nil
	},
	"matches": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var v, c string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &v, &c); err != nil {
			return nil, err
		}
		ver, err := semver.NewVersion(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %v", b.Name(), v, err)
		}
		con, err := semver.NewConstraint(c)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %v", b.Name(), c, err)
		}
		return starlark.Bool(con.Check(ver)), nil
	},
})

var durationModule = module("duration", map[string]func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error){
	"parse": func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
			return nil, err
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", b.Name(), err)
		}
		if d%time.Second == 0 {
			return starlark.MakeInt64(int64(d / time.Second)), nil
		}
		return starlark.Float(d.Seconds()), nil
	},
})

func (e *Evaluator) warnBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &msg); err != nil {
		return nil, err
	}
	d := &diag.Diagnostic{Severity: diag.Warning, Stage: "eval", Message: msg}
	if thread.CallStackDepth() > 1 {
		d.Location, d.Excerpt = e.Locate(thread.CallFrame(1).Pos, "")
	}
	e.Warnings = append(e.Warnings, d)
	return starlark.None, nil
}

// printer sends Starlark print() to the debug writer, if any.
func (e *Evaluator) printer(thread *starlark.Thread, msg string) {
	if e.Debug == nil {
		return
	}
	var buf bytes.Buffer
	label := e.thread.Name
	if thread.CallStackDepth() > 1 {
		pos := thread.CallFrame(1).Pos
		file := pos.Filename()
		if s, rel := e.ScopeOf(file); s != nil && s.ext != nil {
			label, file = s.Label, s.ext.display(rel)
		} else if s != nil {
			label, file = s.Label, rel
		}
		fmt.Fprintf(&buf, "[%s %s:%d:%d", label, file, pos.Line, pos.Col)
	} else {
		fmt.Fprintf(&buf, "[%s", label)
	}
	fmt.Fprintf(&buf, "] %s\n", msg)
	e.Debug.Write(buf.Bytes())
}
