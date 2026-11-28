package render

import (
	"fmt"
	"reflect"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/eval"
	"piri.dev/piri/pkg/k8s/typed"
)

// flatten turns main()'s return value into phases (docs/04 "Entrypoint contract").
func flatten(v starlark.Value, source sourceFunc, dictPos func(*starlark.Dict) (syntax.Position, bool)) ([]*Phase, error) {
	// docs/06 and docs/08 return a dependency's RenderResult directly
	// ("Returning res from main ... merges its phases"); docs/04 says a
	// list. Both work.
	if res, ok := v.(*DepResult); ok {
		v = starlark.NewList([]starlark.Value{res})
	}
	list, ok := v.(starlark.Indexable)
	if _, isStr := v.(starlark.String); !ok || isStr {
		return nil, fmt.Errorf("main(ctx) must return a list, got %s", v.Type())
	}
	f := &flattener{phases: map[string]*Phase{}, dictPosFn: dictPos, source: source}
	mainPhase := f.phase(eval.DefaultPhase(eval.PhaseMain, eval.OrderMain))
	for i := 0; i < list.Len(); i++ {
		if err := f.add(list.Index(i), mainPhase, fmt.Sprintf("main(ctx)[%d]", i), true); err != nil {
			return nil, err
		}
	}
	// CRDs outside an explicit phase go to the built-in crds phase.
	var crds *Phase
	kept := mainPhase.Objects[:0]
	for _, o := range mainPhase.Objects {
		if o.APIVersion() == "apiextensions.k8s.io/v1" && o.Kind() == "CustomResourceDefinition" {
			if crds == nil {
				crds = f.phase(eval.DefaultPhase(eval.PhaseCRDs, eval.OrderCRDs))
			}
			o.Phase = eval.PhaseCRDs
			crds.Objects = append(crds.Objects, o)
			continue
		}
		kept = append(kept, o)
	}
	mainPhase.Objects = kept

	var out []*Phase
	for _, name := range f.order {
		if p := f.phases[name]; len(p.Objects) > 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

// sourceFunc maps the position an object was built at to its package
// label and "file:line:col".
type sourceFunc func(syntax.Position) (pkg, src string)

type flattener struct {
	phases    map[string]*Phase
	order     []string
	dictPosFn func(*starlark.Dict) (syntax.Position, bool)
	source    sourceFunc
}

func (f *flattener) dictPos(d *starlark.Dict) syntax.Position {
	if f.dictPosFn != nil {
		if p, ok := f.dictPosFn(d); ok {
			return p
		}
	}
	return syntax.Position{}
}

func (f *flattener) phase(p *eval.Phase) *Phase {
	ph := &Phase{Name: p.Name, Order: p.Order, When: p.When, Wait: p.Wait, Timeout: p.Timeout, Cleanup: p.Cleanup, OnFailure: p.OnFailure}
	f.phases[p.Name] = ph
	f.order = append(f.order, p.Name)
	return ph
}

func (f *flattener) add(v starlark.Value, into *Phase, path string, topLevel bool) error {
	switch x := v.(type) {
	case starlark.NoneType:
		return nil
	case *eval.Phase:
		if !topLevel {
			return fmt.Errorf("%s: phases cannot be nested", path)
		}
		ph, ok := f.phases[x.Name]
		if ok {
			if !sameOptions(ph, x) {
				return fmt.Errorf("%s: phase %q is declared twice with different options", path, x.Name)
			}
		} else {
			ph = f.phase(x)
		}
		for i, o := range x.Objects {
			if err := f.add(o, ph, fmt.Sprintf("%s.objects[%d]", path, i), false); err != nil {
				return err
			}
		}
		return nil
	case *DepResult:
		// A dependency's result merges into the parent's phases by name.
		for _, dp := range x.phases {
			ph, ok := f.phases[dp.Name]
			if ok {
				if !samePhase(ph, dp) {
					return fmt.Errorf("%s: phase %q of %s has different options than the parent's phase of the same name", path, dp.Name, x.label)
				}
			} else {
				c := *dp
				c.Objects = nil
				ph = &c
				f.phases[dp.Name] = ph
				f.order = append(f.order, dp.Name)
			}
			for _, o := range dp.Objects {
				c := o.clone()
				c.Phase = ph.Name
				ph.Objects = append(ph.Objects, c)
			}
		}
		return nil
	case *typed.Object:
		if x.Def().GVK == nil {
			return fmt.Errorf("%s: %s is not a top-level Kubernetes kind and cannot be rendered on its own", path, x.TypeName())
		}
		return f.object(x, into, path, x.Pos, true)
	case *starlark.Dict:
		return f.object(x, into, path, f.dictPos(x), false)
	case starlark.String, starlark.Bytes:
		return fmt.Errorf("%s: unsupported value of type %s", path, v.Type())
	case starlark.Indexable:
		for i := 0; i < x.Len(); i++ {
			if err := f.add(x.Index(i), into, fmt.Sprintf("%s[%d]", path, i), topLevel); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("%s: unsupported value of type %s (want a Kubernetes object, dict, list, phase or None)", path, v.Type())
}

func (f *flattener) object(v starlark.Value, into *Phase, path string, pos syntax.Position, isTyped bool) error {
	p, err := typed.ToPlain(v)
	if err != nil {
		return fmt.Errorf("%s: %v", path, err)
	}
	m := p.(map[string]any)
	if _, ok := m["apiVersion"].(string); !ok {
		return fmt.Errorf("%s: object has no apiVersion", path)
	}
	if _, ok := m["kind"].(string); !ok {
		return fmt.Errorf("%s: object has no kind", path)
	}
	pkg, src := "", ""
	if f.source != nil {
		pkg, src = f.source(pos)
	} else if pos.IsValid() {
		src = pos.String()
	}
	into.Objects = append(into.Objects, &Object{Data: m, Phase: into.Name, Package: pkg, Source: src, Pos: pos, Typed: isTyped, Fields: fieldPositions(v, pos, f.dictPosFn)})
	return nil
}

// fieldPositions returns where the parts of object v were built, by data
// path, leaving out parts built where the object was (pos).
func fieldPositions(v starlark.Value, pos syntax.Position, dictPos func(*starlark.Dict) (syntax.Position, bool)) map[string]syntax.Position {
	var out map[string]syntax.Position
	var walk func(v starlark.Value, path string)
	walk = func(v starlark.Value, path string) {
		if path != "" {
			var p syntax.Position
			switch x := v.(type) {
			case *typed.Object:
				p = x.Pos
			case *starlark.Dict:
				if dictPos != nil {
					p, _ = dictPos(x)
				}
			}
			if p.IsValid() && p != pos {
				if out == nil {
					out = map[string]syntax.Position{}
				}
				out[path] = p
			}
		}
		switch x := v.(type) {
		case starlark.String, starlark.Bytes:
		case starlark.IterableMapping:
			for _, kv := range x.Items() {
				if k, ok := kv[0].(starlark.String); ok {
					sub := string(k)
					if path != "" {
						sub = path + "." + sub
					}
					walk(kv[1], sub)
				}
			}
		case starlark.Indexable:
			for i := 0; i < x.Len(); i++ {
				walk(x.Index(i), fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	walk(v, "")
	return out
}

func samePhase(a, b *Phase) bool {
	return a.Order == b.Order && reflect.DeepEqual(a.When, b.When) && a.Wait == b.Wait &&
		a.Timeout == b.Timeout && a.Cleanup == b.Cleanup && a.OnFailure == b.OnFailure
}

func sameOptions(p *Phase, x *eval.Phase) bool {
	return p.Order == x.Order && reflect.DeepEqual(p.When, x.When) && p.Wait == x.Wait &&
		p.Timeout == x.Timeout && p.Cleanup == x.Cleanup && p.OnFailure == x.OnFailure
}
