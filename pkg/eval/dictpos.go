package eval

import (
	"fmt"
	"reflect"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// posBuiltin is the hidden predeclared function that records where an
// object dict literal was written. go.starlark.net keeps no position on
// dict values, so before compiling a file the loader rewrites every dict
// literal with a literal "kind" or "name" key, {"kind": ...}, into
// __piri_at({"kind": ...}). The call returns the dict unchanged and records
// its position, so `# Source:` comments and diagnostics can point at dict
// objects the same way they point at typed constructors. "name" covers the
// named parts of an object (containers, volumes, ports), so policy findings
// about a container point at the container.
const posBuiltin = "__piri_at"

func (e *Evaluator) atBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) != 1 || len(kwargs) != 0 {
		return nil, fmt.Errorf("%s: internal function called with wrong arguments", b.Name())
	}
	if d, ok := args[0].(*starlark.Dict); ok {
		// Like typed constructors, attribute objects built in @std helpers
		// to the first caller outside the standard library.
		for i := 1; i < thread.CallStackDepth(); i++ {
			if fr := thread.CallFrame(i); !strings.HasPrefix(fr.Pos.Filename(), "@std//") {
				e.dictPos[d] = fr.Pos
				break
			}
		}
	}
	return args[0], nil
}

// DictPos returns where a tracked dict literal was written, if recorded.
func (e *Evaluator) DictPos(d *starlark.Dict) (syntax.Position, bool) {
	p, ok := e.dictPos[d]
	return p, ok
}

var (
	exprType      = reflect.TypeFor[syntax.Expr]()
	exprSliceType = reflect.TypeFor[[]syntax.Expr]()
)

// typeExprFields are the fields of syntax nodes that hold type
// expressions ("*": the whole node), which the rewrite leaves alone: a
// dict in a type, as in struct[{"name": str}], is not a value.
var typeExprFields = map[reflect.Type]map[string]bool{
	reflect.TypeFor[syntax.AssignStmt]():     {"Type": true},
	reflect.TypeFor[syntax.DefStmt]():        {"ParamTypes": true, "ResultType": true},
	reflect.TypeFor[syntax.VarStmt]():        {"Type": true},
	reflect.TypeFor[syntax.CastExpr]():       {"Type": true},
	reflect.TypeFor[syntax.IsInstanceExpr](): {"Type": true},
	reflect.TypeFor[syntax.TypeAliasStmt]():  {"*": true},
	reflect.TypeFor[syntax.TypeApplyExpr]():  {"*": true},
}

// tagObjectDicts rewrites tracked dict literals in f (see posBuiltin).
func tagObjectDicts(f *syntax.File) {
	rewrite(reflect.ValueOf(f))
}

func rewrite(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			rewrite(v.Elem())
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			el := v.Index(i)
			rewrite(el)
			if v.Type() == exprSliceType {
				if w := wrap(el.Interface().(syntax.Expr)); w != nil {
					el.Set(reflect.ValueOf(w))
				}
			}
		}
	case reflect.Struct:
		skip := typeExprFields[v.Type()]
		if skip["*"] {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			fv := v.Field(i)
			if !fv.CanSet() || skip[v.Type().Field(i).Name] {
				continue
			}
			rewrite(fv)
			if fv.Type() == exprType && !fv.IsNil() {
				if w := wrap(fv.Interface().(syntax.Expr)); w != nil {
					fv.Set(reflect.ValueOf(w))
				}
			}
		}
	}
}

// wrap returns __piri_at(x) for a tracked dict literal, or nil.
func wrap(x syntax.Expr) syntax.Expr {
	d, ok := x.(*syntax.DictExpr)
	if !ok || !isTrackedLiteral(d) {
		return nil
	}
	return &syntax.CallExpr{
		Fn:     &syntax.Ident{NamePos: d.Lbrace, Name: posBuiltin},
		Lparen: d.Lbrace,
		Args:   []syntax.Expr{d},
		Rparen: d.Rbrace,
	}
}

func isTrackedLiteral(d *syntax.DictExpr) bool {
	for _, e := range d.List {
		if ent, ok := e.(*syntax.DictEntry); ok {
			if lit, ok := ent.Key.(*syntax.Literal); ok && lit.Token == syntax.STRING && (lit.Value == "kind" || lit.Value == "name") {
				return true
			}
		}
	}
	return false
}
