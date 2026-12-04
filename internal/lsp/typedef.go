package lsp

import (
	"fmt"
	"regexp"
	"strings"

	"go.starlark.net/syntax"

	"piri.dev/piri/pkg/k8s/types"
	"piri.dev/piri/pkg/schema"
)

// Go to type definition: from a value (a field, a variable, a values key)
// to the definition of its type. For Kubernetes types that is the def in
// the module's stub; list and map fields go to their element type.

// subject returns the type of the value under the cursor.
func (x *at) subject() typ {
	a := x.a
	switch n := x.node.(type) {
	case *syntax.Ident:
		switch p := x.parent().(type) {
		case *syntax.DotExpr:
			if p.Name == n {
				return a.attr(a.typeOf(x.f, p.X, 0), n.Name)
			}
		case *syntax.BinaryExpr:
			if call, ok := x.grandparent().(*syntax.CallExpr); ok && p.Op == syntax.EQ && p.X == n {
				t, _ := a.kwargType(a.typeOf(x.f, call.Fn, 0), n.Name)
				return t
			}
		case *syntax.LoadStmt:
			for i := range p.To {
				if p.To[i] == n || p.From[i] == n {
					label, _ := p.Module.Value.(string)
					return a.loadSymbol(x.f, label, p.From[i].Name, 0)
				}
			}
		}
		return a.bindingType(a.lookup(x.f, n.Name, n.NamePos), 0)
	case *syntax.Literal:
		key, _ := n.Value.(string)
		switch p := x.parent().(type) {
		case *syntax.DictEntry:
			if p.Key == n {
				t, _ := a.keyType(a.indexable(a.expected(x.f, x.chain, len(x.chain)-3)), key)
				return t
			}
		case *syntax.IndexExpr:
			if p.Y == n {
				return a.index(a.typeOf(x.f, p.X, 0), key)
			}
		case *syntax.CallExpr:
			fn, _ := a.typeOf(x.f, p.Fn, 0).(*funcT)
			if fn != nil && len(p.Args) > 1 && p.Args[1] == n {
				switch fn.name {
				case "s.k8s":
					return a.k8sCtor(stringArg(p, 0), key)
				case "s.crd":
					return a.crdCtor(x.f.scope, stringArg(p, 0), key)
				}
			}
		}
	}
	return nil
}

// typeTargetOf is the definition of type t.
func (a *analysis) typeTargetOf(t typ) *target {
	switch t := t.(type) {
	case *k8sT, *ctorT:
		return a.k8sTypeTarget(t)
	case *valT:
		s := t.s
		for s != nil && (s.Kind == schema.List || s.Kind == schema.Map) {
			s = s.Items
		}
		if s != nil && s.Kind == schema.K8s {
			return a.k8sTypeTarget(&k8sT{f: s.K8sField})
		}
		return a.schemaTarget(t.scope, t.path)
	case *valsT:
		return a.typeTargetOf(t.alts[0])
	case *funcT:
		if t.def != nil {
			return &target{f: t.file, id: t.def.Name}
		}
	}
	return nil
}

// k8sTypeName names the object type of a Kubernetes value ("IngressSpec").
func (a *analysis) k8sTypeName(t typ) string {
	var f *types.Field
	switch t := t.(type) {
	case *k8sT:
		f = t.f
	case *valT:
		if t.s.Kind != schema.K8s {
			return ""
		}
		f = t.s.K8sField
	default:
		return ""
	}
	for f != nil && (f.Kind == types.KindArray || f.Kind == types.KindMap) {
		f = f.Items
	}
	if f == nil || f.Kind != types.KindObject {
		return ""
	}
	if td := a.objDef(f); td != nil && td.Name != "" {
		return td.Name
	}
	return ""
}

// typeLink is a markdown line linking to the type of a Kubernetes value,
// for hovers.
func (s *Server) typeLink(a *analysis, t typ) string {
	name := a.k8sTypeName(t)
	if name == "" {
		return ""
	}
	tg := a.typeTargetOf(t)
	if tg == nil {
		return ""
	}
	locs := s.locations(tg)
	if len(locs) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nType: [`%s`](%s#L%d)", name, locs[0].URI, locs[0].Range.Start.Line+1)
}

func (s *Server) typeDefinitionStar(doc *document, off int) []Location {
	x := s.starAt(doc, off)
	if x == nil {
		return nil
	}
	t := x.a.typeTargetOf(x.subject())
	if t == nil {
		return nil
	}
	return s.locations(t)
}

func (s *Server) typeDefinitionValues(d *document, off int) []Location {
	path, _, _, ok := keyAt(d, off)
	if !ok {
		return nil
	}
	vf := s.classify(d.path, d.t.src)
	if vf == nil {
		return nil
	}
	a := s.newAnalysis(vf.m)
	t, ok := a.valuesAt(vf, path)
	if !ok {
		return nil
	}
	if tg := a.typeTargetOf(t); tg != nil {
		return s.locations(tg)
	}
	return nil
}

// Stubs.

var stubParamRe = regexp.MustCompile(`^    ([A-Za-z_][A-Za-z0-9_]*): `)

// stubFieldType returns the type of the field declared on a stub line
// when the cursor is on the field's name: ("networking.k8s.io/v1",
// "IngressSpec").
func (a *analysis) stubFieldType(d *document, off int, module string) (string, string, bool) {
	line := d.t.position(off).Line
	l := d.t.line(line)
	m := stubParamRe.FindStringSubmatchIndex(l)
	if col := off - d.t.lines[line]; m == nil || col < m[2] || col > m[3] {
		return "", "", false
	}
	// The def the parameter belongs to.
	for i := line - 1; i >= 0; i-- {
		dl := d.t.line(i)
		if !strings.HasPrefix(dl, "def ") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(dl, "def "), "(")
		td := a.m.bundle.Module(module)[name]
		if td == nil {
			return "", "", false
		}
		f := td.Fields[l[m[2]:m[3]]]
		for f != nil && f.Kind != types.KindObject {
			f = f.Items
		}
		if f == nil {
			return "", "", false
		}
		if o := a.objDef(f); o != nil && o.Name != "" {
			return o.Module, o.Name, true
		}
		return "", "", false
	}
	return "", "", false
}
