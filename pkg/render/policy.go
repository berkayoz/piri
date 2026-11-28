package render

import (
	"errors"
	"fmt"
	"strconv"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/policy"
)

// violationCtor is the constructor name of violation() structs.
const violationCtor = "violation"

// violationBuiltin implements violation(id, level, message) in policy files.
func violationBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var id, level, msg string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "id", &id, "level", &level, "message", &msg); err != nil {
		return nil, err
	}
	if err := policy.CheckCustomID(id); err != nil {
		return nil, fmt.Errorf("%s: %v", b.Name(), err)
	}
	if l := policy.Level(level); l != policy.Error && l != policy.Warn {
		return nil, fmt.Errorf("%s: level must be \"error\" or \"warn\", got %q", b.Name(), level)
	}
	return starlarkstruct.FromStringDict(starlark.String(violationCtor), starlark.StringDict{
		"id": starlark.String(id), "level": starlark.String(level), "message": starlark.String(msg),
	}), nil
}

// starlarkPolicy runs the check(obj, ctx) function of each Starlark policy
// file on every object (docs/06 "Configuration and custom rules"). Each
// call to Result.Policy gets a fresh sandbox with the render's step budget.
func (res *Result) starlarkPolicy(cfg *policy.Config, objs []*Object) ([]policy.Violation, error) {
	if cfg == nil || len(cfg.Starlark) == 0 {
		return nil, nil
	}
	if res.prof == nil {
		return nil, stageErr("policy", errors.New("Starlark policies need a result from Render"))
	}
	ev, err := eval.New(eval.Options{Profile: res.prof, CRDs: res.crds, MaxSteps: res.maxSteps, Debug: res.debug})
	if err != nil {
		return nil, stageErr("policy", err)
	}
	ctx := ev.ExternalCtx(res.vals, res.Release)
	dr := &DepResult{conv: ev.Converter(), crds: res.crds}
	copies := make([]starlark.Value, len(objs))
	for i, o := range objs {
		v, err := dr.typedCopy(o)
		if err != nil {
			return nil, stageErr("policy", err)
		}
		v.Freeze()
		copies[i] = v
	}
	extra := starlark.StringDict{violationCtor: starlark.NewBuiltin(violationCtor, violationBuiltin)}
	var out []policy.Violation
	for i, s := range cfg.Starlark {
		fail := func(err error) error {
			return diag.New("eval", fmt.Sprintf("policy %s: %v", s.File, err))
		}
		sc, err := ev.AddExternal("policy."+strconv.Itoa(i), s.File, s.Sources, extra)
		if err != nil {
			return nil, fail(err)
		}
		globals, err := ev.LoadExternal(sc)
		if err != nil {
			return nil, ev.Diagnose("eval", err)
		}
		check, err := eval.RequireFunc(globals, s.File, "check")
		if err != nil {
			return nil, fail(err)
		}
		for j, o := range objs {
			r, err := ev.Call(check, copies[j], ctx)
			if err != nil {
				return nil, ev.Diagnose("eval", err)
			}
			if r == starlark.None {
				continue
			}
			seq, ok := r.(starlark.Iterable)
			if _, isStr := r.(starlark.String); !ok || isStr {
				return nil, fail(fmt.Errorf("check() must return a list of violation(), got %s", r.Type()))
			}
			it := seq.Iterate()
			var x starlark.Value
			for it.Next(&x) {
				st, ok := x.(*starlarkstruct.Struct)
				if !ok || st.Constructor() != starlark.String(violationCtor) {
					it.Done()
					return nil, fail(fmt.Errorf("check() returned %s for %s; want violation(id, level, message)", x.Type(), o.Ref()))
				}
				id, _ := st.Attr("id")
				lv, _ := st.Attr("level")
				msg, _ := st.Attr("message")
				rule := string(id.(starlark.String))
				l := cfg.LevelOf(rule, policy.Level(lv.(starlark.String)))
				if l == policy.Off {
					continue
				}
				out = append(out, policy.Violation{Rule: rule, Level: l, Object: j, Ref: o.Ref(), Message: string(msg.(starlark.String))})
			}
			it.Done()
		}
	}
	for _, w := range ev.Warnings {
		w.Stage = "policy"
		res.Warnings = append(res.Warnings, w)
	}
	return out, nil
}
