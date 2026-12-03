package eval

import (
	"fmt"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/startype"
)

// Built-in phases.
const (
	PhaseCRDs = "crds"
	PhaseMain = "main"

	OrderCRDs = -100
	OrderMain = 0
)

var (
	validWhen      = []string{"install", "upgrade", "rollback", "uninstall"}
	validWait      = []string{"ready", "complete", "none"}
	validCleanup   = []string{"never", "on_success", "always", "before_next"}
	validOnFailure = []string{"abort", "continue"}
)

// Phase is a lifecycle phase value returned from main().
type Phase struct {
	Name      string
	Order     int
	When      []string
	Wait      string
	Timeout   string
	Cleanup   string
	OnFailure string
	Objects   []starlark.Value
	frozen    bool
}

// DefaultPhase returns the options of an implicit phase.
func DefaultPhase(name string, order int) *Phase {
	return &Phase{Name: name, Order: order, When: []string{"install", "upgrade", "rollback"}, Wait: "ready", Cleanup: "never", OnFailure: "abort"}
}

func (p *Phase) String() string        { return fmt.Sprintf("phase(%q, %d objects)", p.Name, len(p.Objects)) }
func (p *Phase) Type() string          { return "phase" }
func (p *Phase) Truth() starlark.Bool  { return starlark.True }
func (p *Phase) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: phase") }
func (p *Phase) Freeze() {
	if p.frozen {
		return
	}
	p.frozen = true
	for _, o := range p.Objects {
		o.Freeze()
	}
}

func oneOf(fn, arg, v string, allowed []string) error {
	for _, a := range allowed {
		if a == v {
			return nil
		}
	}
	return fmt.Errorf("%s: %s must be one of %s, got %q", fn, arg, strings.Join(allowed, ", "), v)
}

// phaseTypeValue is the type name Phase, exported by @std//lifecycle.
var phaseTypeValue = starlark.NewTypeValue(types.WrapType("Phase", PhaseType))

// phaseFunc is phase() of @std//lifecycle.
var phaseFunc = startype.Builtin(startype.NewFunction("phase",
	"(name: str, objects: Collection[Any], order: int = ..., when: Collection[str] | None = ..., wait: str = ..., timeout: str = ..., cleanup: str = ..., on_failure: str = ...) -> Phase",
	startype.Env(PhaseType),
	"A named, ordered group of objects with lifecycle semantics. Phases replace Helm hooks.",
	"name", "Phase name.",
	"objects", "Objects in the phase.",
	"order", "Phases run in ascending order. Built-ins: `crds` = -100, `main` = 0. Ties are broken by name.",
	"when", "Operations in which the phase runs: `install`, `upgrade`, `rollback`, `uninstall`. Default `[\"install\", \"upgrade\", \"rollback\"]`.",
	"wait", "`\"ready\"` (default), `\"complete\"` (Jobs succeeded) or `\"none\"`.",
	"timeout", "Per-phase wait timeout (a duration); default: the release's `apply.timeout`.",
	"cleanup", "When the objects are deleted: `\"never\"` (default), `\"on_success\"`, `\"always\"`, `\"before_next\"`.",
	"on_failure", "`\"abort\"` (default) or `\"continue\"`, which records a warning and proceeds."), phaseBuiltin)

func phaseBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		name    string
		objects starlark.Value
		order                  = 0
		when    starlark.Value = starlark.None
		wait                   = "ready"
		timeout                = ""
		cleanup                = "never"
		onFail                 = "abort"
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"name", &name, "objects", &objects, "order?", &order, "when?", &when,
		"wait?", &wait, "timeout?", &timeout, "cleanup?", &cleanup, "on_failure?", &onFail); err != nil {
		return nil, err
	}
	fn := "phase(" + fmt.Sprintf("%q", name) + ")"
	if name == PhaseMain || name == PhaseCRDs {
		return nil, fmt.Errorf("%s: %q is a built-in phase; objects outside phase() go there automatically", fn, name)
	}
	if name == "" || strings.ContainsAny(name, " /") {
		return nil, fmt.Errorf("phase: invalid name %q", name)
	}
	p := DefaultPhase(name, order)
	if when != starlark.None {
		it, ok := when.(starlark.Iterable)
		if !ok {
			return nil, fmt.Errorf("%s: when must be a list of operations", fn)
		}
		p.When = nil
		iter := it.Iterate()
		var x starlark.Value
		for iter.Next(&x) {
			s, ok := x.(starlark.String)
			if !ok {
				iter.Done()
				return nil, fmt.Errorf("%s: when must contain strings", fn)
			}
			if err := oneOf(fn, "when", string(s), validWhen); err != nil {
				iter.Done()
				return nil, err
			}
			p.When = append(p.When, string(s))
		}
		iter.Done()
		if len(p.When) == 0 {
			return nil, fmt.Errorf("%s: when must not be empty", fn)
		}
	}
	for _, chk := range []struct {
		arg, v  string
		allowed []string
	}{
		{"wait", wait, validWait}, {"cleanup", cleanup, validCleanup}, {"on_failure", onFail, validOnFailure},
	} {
		if err := oneOf(fn, chk.arg, chk.v, chk.allowed); err != nil {
			return nil, err
		}
	}
	if timeout != "" {
		if _, err := time.ParseDuration(timeout); err != nil {
			return nil, fmt.Errorf("%s: timeout: %v", fn, err)
		}
	}
	p.Wait, p.Timeout, p.Cleanup, p.OnFailure = wait, timeout, cleanup, onFail
	elems, ok := objects.(starlark.Iterable)
	if !ok {
		return nil, fmt.Errorf("%s: objects must be a list", fn)
	}
	iter := elems.Iterate()
	defer iter.Done()
	var x starlark.Value
	for iter.Next(&x) {
		if _, nested := x.(*Phase); nested {
			return nil, fmt.Errorf("%s: phases cannot be nested", fn)
		}
		p.Objects = append(p.Objects, x)
	}
	return p, nil
}
