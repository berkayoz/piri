package typed

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
	st "go.starlark.net/types"

	"piri.dev/piri/pkg/k8s/quantity"
	"piri.dev/piri/pkg/k8s/types"
)

// Converter turns Starlark values into typed values for one type bundle.
// CRD types (pkg/k8s/crd) use the same converter: their fields are inline
// types, apart from metadata, which refers to the bundle's ObjectMeta.
type Converter struct {
	Bundle *types.Bundle
	// DictPos returns where a dict literal was written, if known. Typed
	// objects converted from such a dict keep its position.
	DictPos func(*starlark.Dict) (syntax.Position, bool)
	modules map[string]starlark.StringDict
	ctors   map[*types.TypeDef]*Constructor
	kinds   map[*types.TypeDef]*KindConstructor

	recMu sync.Mutex
	recs  map[*types.TypeDef]*st.Record
}

// NewConverter returns a Converter for the bundle.
func NewConverter(b *types.Bundle) *Converter {
	return &Converter{Bundle: b, modules: map[string]starlark.StringDict{}, ctors: map[*types.TypeDef]*Constructor{}, kinds: map[*types.TypeDef]*KindConstructor{}, recs: map[*types.TypeDef]*st.Record{}}
}

// Constructors returns the kind constructors for a set of CRD kinds keyed
// by exported name (an @crd module). Each kind gets one constructor, shared
// by every module that exports it; KindConstructor.type(path) reaches the
// nested schemas.
func (c *Converter) Constructors(defs map[string]*types.TypeDef) starlark.StringDict {
	m := make(starlark.StringDict, len(defs))
	for name, def := range defs {
		k, ok := c.kinds[def]
		if !ok {
			k = &KindConstructor{conv: c, name: name, def: def, fn: c.constructor(name, def).Builtin}
			c.kinds[def] = k
		}
		m[name] = k
	}
	c.addShapes(m, defs)
	return m
}

// addShapes adds the dict-shape companion of each type, XDict for X, as
// a type name (for annotations: def labels() -> ObjectMetaDict), unless
// the module has a type of that name. For CRD kinds, it also adds the
// records of their inline schemas and their shapes
// (ServiceMonitorSpecEndpoints, ServiceMonitorSpecEndpointsDict), the
// types of ServiceMonitor["spec.endpoints[]"] and of its dicts.
func (c *Converter) addShapes(m starlark.StringDict, defs map[string]*types.TypeDef) {
	add := func(t interface {
		st.Constructor
		Name() string
	}) {
		if _, taken := m[t.Name()]; !taken {
			m[t.Name()] = starlark.NewTypeValue(t)
		}
	}
	for _, name := range sortedNames(defs) {
		def := defs[name]
		if len(def.Fields) == 0 && def.Open {
			continue
		}
		r := c.Record(def)
		if s := r.DictShape(); s != nil {
			add(s)
		}
		if def.GVK == nil || typeSetOf(c.Bundle).defName[def] != "" {
			continue
		}
		c.recMu.Lock()
		var nested []*st.Record
		walkInline(def, func(d *types.TypeDef) {
			if n := c.recs[d]; n != nil && n != r {
				nested = append(nested, n)
			}
		})
		c.recMu.Unlock()
		for _, n := range nested {
			add(n)
			if s := n.DictShape(); s != nil {
				add(s)
			}
		}
	}
}

func sortedNames(defs map[string]*types.TypeDef) []string {
	names := make([]string, 0, len(defs))
	for k := range defs {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// walkInline calls fn for the inline object schemas within def, depth
// first in field order.
func walkInline(def *types.TypeDef, fn func(*types.TypeDef)) {
	for _, name := range sortedFields(def) {
		f := def.Fields[name]
		for (f.Kind == types.KindArray || f.Kind == types.KindMap) && f.Items != nil {
			f = f.Items
		}
		if f.Kind == types.KindObject && f.Obj != nil {
			fn(f.Obj)
			walkInline(f.Obj, fn)
		}
	}
}

// FromPlain builds a typed object of type def from a plain object tree
// (e.g. a rendered object), with every field checked.
func (c *Converter) FromPlain(def *types.TypeDef, data map[string]any) (*Object, error) {
	v, err := FromPlain(data)
	if err != nil {
		return nil, err
	}
	o := c.newObject(def, def.Name)
	items, _ := mappingItems(v)
	for _, kv := range items {
		if err := c.setField(o, string(kv[0].(starlark.String)), kv[1], def.Name); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// Module returns the constructors exported by @k8s//<path>, e.g. "apps/v1".
func (c *Converter) Module(path string) (starlark.StringDict, error) {
	if m, ok := c.modules[path]; ok {
		return m, nil
	}
	defs := c.Bundle.Module(path)
	if defs == nil {
		return nil, fmt.Errorf("unknown module @k8s//%s for Kubernetes %s%s", path, c.Bundle.KubeVersion,
			ModuleHint(path, c.Bundle.Modules()))
	}
	m := make(starlark.StringDict, 2*len(defs))
	for name, def := range defs {
		m[name] = c.constructor(name, def)
	}
	c.addShapes(m, defs)
	c.modules[path] = m
	return m, nil
}

func (c *Converter) constructor(name string, def *types.TypeDef) *Constructor {
	b := starlark.NewBuiltin(name, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(args) > 0 {
			return nil, fmt.Errorf("%s: fields must be passed as keyword arguments (e.g. %s(metadata = {...}))", name, name)
		}
		o := c.newObject(def, name)
		if def.GVK != nil {
			o.fields["apiVersion"] = starlark.String(def.GVK.APIVersion())
			o.fields["kind"] = starlark.String(def.GVK.Kind)
		}
		// Record the first call site outside the standard library, so
		// objects built by @std helpers point at the user's code.
		for d := 1; d < thread.CallStackDepth(); d++ {
			if fr := thread.CallFrame(d); !strings.HasPrefix(fr.Pos.Filename(), "@std//") {
				o.Pos = fr.Pos
				break
			}
		}
		for _, kv := range kwargs {
			k := string(kv[0].(starlark.String))
			if def.GVK != nil && (k == "apiVersion" || k == "kind") {
				want := def.GVK.APIVersion()
				if k == "kind" {
					want = def.GVK.Kind
				}
				if s, ok := kv[1].(starlark.String); !ok || string(s) != want {
					return nil, fmt.Errorf("%s.%s: must be %q (it is set automatically)", name, k, want)
				}
				continue
			}
			if err := c.setField(o, k, kv[1], ""); err != nil {
				return nil, err
			}
		}
		return o, nil
	})
	return &Constructor{Builtin: b, typ: c.Record(def)}
}

func (c *Converter) newObject(def *types.TypeDef, typeName string) *Object {
	return &Object{conv: c, def: def, typeName: typeName, fields: map[string]starlark.Value{}}
}

func (c *Converter) setField(o *Object, name string, v starlark.Value, path string) error {
	f, ok := o.def.Fields[name]
	if !ok {
		if !o.def.Open {
			return c.unknownField(path, o.def, name)
		}
		f = &types.Field{Kind: types.KindAny}
	}
	if v == starlark.None {
		delete(o.fields, name)
		return nil
	}
	cv, err := c.Convert(f, v, join(path, name))
	if err != nil {
		return err
	}
	o.fields[name] = cv
	return nil
}

func (c *Converter) mergeInto(o *Object, patch starlark.Value, path string) error {
	items, ok := mappingItems(patch)
	if !ok {
		return fmt.Errorf("%smerge expects a dict, got %s", prefix(path), patch.Type())
	}
	for _, kv := range items {
		k, ok := kv[0].(starlark.String)
		if !ok {
			return fmt.Errorf("%s: field names must be strings, got %s", path, kv[0].Type())
		}
		if cur, ok := o.fields[string(k)].(*Object); ok {
			if _, isMap := mappingItems(kv[1]); isMap {
				if err := c.mergeInto(cur, kv[1], join(path, string(k))); err != nil {
					return err
				}
				continue
			}
		}
		if err := c.setField(o, string(k), kv[1], path); err != nil {
			return err
		}
	}
	return nil
}

func (c *Converter) unknownField(path string, def *types.TypeDef, name string) error {
	names := make([]string, 0, len(def.Fields))
	for k := range def.Fields {
		names = append(names, k)
	}
	return fmt.Errorf("%sunknown field %q%s", prefix(path), name, hint(name, names))
}

// join appends a field name to a path; the root path is "".
func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// prefix renders "path: " or "" for the root.
func prefix(path string) string {
	if path == "" {
		return ""
	}
	return path + ": "
}

// Convert checks v against field schema f and returns the stored value.
// Object-typed values become *Object; lists and dicts are copied with
// converted elements. The result never shares mutable state with v.
func (c *Converter) Convert(f *types.Field, v starlark.Value, path string) (starlark.Value, error) {
	switch f.Kind {
	case types.KindAny:
		// Typed objects own their contents (copy on assignment), also in
		// free-form fields.
		return deepCopyValue(v), nil
	case types.KindObject:
		def := c.Bundle.Type(f)
		if def == nil {
			return v, nil
		}
		// Assignment copies: a field owns its value, whether it was given
		// as a dict or as a typed object, so reusing one object in two
		// places can't make them change together.
		if o, ok := v.(*Object); ok && o.def == def {
			return o.deepCopy(), nil
		}
		items, ok := mappingItems(v)
		if !ok {
			return nil, fmt.Errorf("%swant object (dict), got %s", prefix(path), v.Type())
		}
		name := def.Name
		if name == "" {
			name = "object"
		}
		o := c.newObject(def, name)
		if d, ok := v.(*starlark.Dict); ok && c.DictPos != nil {
			o.Pos, _ = c.DictPos(d)
		}
		for _, kv := range items {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("%sfield names must be strings, got %s", prefix(path), kv[0].Type())
			}
			if err := c.setField(o, string(k), kv[1], path); err != nil {
				return nil, err
			}
		}
		return o, nil
	case types.KindArray:
		elems, ok := seqElems(v)
		if !ok {
			return nil, fmt.Errorf("%swant list, got %s", prefix(path), v.Type())
		}
		out := make([]starlark.Value, 0, len(elems))
		for i, e := range elems {
			if e == starlark.None {
				return nil, fmt.Errorf("%s[%d]: None is not allowed in lists", path, i)
			}
			ce, err := c.Convert(f.Items, e, fmt.Sprintf("%s[%d]", pathOr(path), i))
			if err != nil {
				return nil, err
			}
			out = append(out, ce)
		}
		return c.newList(f.Items, path, out), nil
	case types.KindMap:
		items, ok := mappingItems(v)
		if !ok {
			return nil, fmt.Errorf("%swant dict, got %s", prefix(path), v.Type())
		}
		d := c.newMap(f.Items, path, len(items))
		for _, kv := range items {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("%skeys must be strings, got %s", prefix(path), kv[0].Type())
			}
			if kv[1] == starlark.None {
				continue
			}
			cv, err := c.Convert(f.Items, kv[1], fmt.Sprintf("%s[%q]", pathOr(path), string(k)))
			if err != nil {
				return nil, err
			}
			_ = d.d.SetKey(k, cv)
		}
		return d, nil
	default:
		if q, ok := v.(quantity.Value); ok && (f.Kind == types.KindQuantity || f.Kind == types.KindIntOrString || f.Kind == types.KindString) {
			// quantity.parse() results are stored in canonical string form.
			return starlark.String(q.String()), nil
		}
		if err := checkScalar(f, v, path); err != nil {
			return nil, err
		}
		return v, nil
	}
}

// checkScalar validates a Starlark scalar against a scalar field kind.
func checkScalar(f *types.Field, v starlark.Value, path string) error {
	switch f.Kind {
	case types.KindString:
		s, ok := v.(starlark.String)
		if !ok {
			return typeErr(path, "string", v)
		}
		return checkEnum(f, string(s), path)
	case types.KindInteger:
		i, ok := v.(starlark.Int)
		if !ok {
			return typeErr(path, "int", v)
		}
		return checkIntRange(f, i, path)
	case types.KindNumber:
		switch v.(type) {
		case starlark.Int, starlark.Float:
			return nil
		}
		return typeErr(path, "number", v)
	case types.KindBoolean:
		if _, ok := v.(starlark.Bool); !ok {
			return typeErr(path, "bool", v)
		}
		return nil
	case types.KindIntOrString:
		switch v.(type) {
		case starlark.Int, starlark.String:
			return nil
		}
		return typeErr(path, "int or string", v)
	case types.KindQuantity:
		switch x := v.(type) {
		case starlark.Int, starlark.Float:
			return nil
		case starlark.String:
			if _, err := quantity.Parse(string(x)); err != nil {
				return fmt.Errorf("%s: %v", path, err)
			}
			return nil
		}
		return typeErr(path, "quantity (string or number)", v)
	}
	return nil
}

func checkEnum(f *types.Field, s, path string) error {
	if len(f.Enum) == 0 {
		return nil
	}
	for _, e := range f.Enum {
		if e == s {
			return nil
		}
	}
	return fmt.Errorf("%s: %q is not one of %s", path, s, quoteList(f.Enum))
}

func checkIntRange(f *types.Field, i starlark.Int, path string) error {
	n, ok := i.Int64()
	if !ok {
		return fmt.Errorf("%s: integer %s out of range", path, i)
	}
	if f.Format == "int32" && (n < math.MinInt32 || n > math.MaxInt32) {
		return fmt.Errorf("%s: integer %d out of int32 range", path, n)
	}
	return nil
}

func typeErr(path, want string, got starlark.Value) error {
	return fmt.Errorf("%s: want %s, got %s %s", path, want, got.Type(), truncate(got.String(), 40))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func quoteList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(q, ", ")
}

// mappingItems returns the items of any mapping-like Starlark value.
func mappingItems(v starlark.Value) ([]starlark.Tuple, bool) {
	switch x := v.(type) {
	case starlark.IterableMapping:
		return x.Items(), true
	case *starlarkstruct.Struct:
		names := x.AttrNames()
		out := make([]starlark.Tuple, 0, len(names))
		for _, n := range names {
			av, err := x.Attr(n)
			if err != nil {
				continue
			}
			out = append(out, starlark.Tuple{starlark.String(n), av})
		}
		return out, true
	}
	return nil, false
}

// seqElems returns the elements of a list-like Starlark value.
func seqElems(v starlark.Value) ([]starlark.Value, bool) {
	switch v.(type) {
	case starlark.String, starlark.Bytes:
		return nil, false
	}
	idx, ok := v.(starlark.Indexable)
	if !ok {
		return nil, false
	}
	out := make([]starlark.Value, idx.Len())
	for i := range out {
		out[i] = idx.Index(i)
	}
	return out, true
}

// hint returns a ` (did you mean "x"?)` suffix when a close match exists.
func hint(name string, candidates []string) string {
	limit := len(name) / 3
	if limit < 2 {
		limit = 2
	}
	best, bestD := "", math.MaxInt
	sort.Strings(candidates)
	ln := strings.ToLower(name)
	for _, c := range candidates {
		lc := strings.ToLower(c)
		d := levenshtein(ln, lc)
		// Close by edit distance, or sharing a long prefix
		// (replicaCount -> replicas).
		p := commonPrefix(ln, lc)
		if d > limit && (p < 5 || float64(p) < 0.6*float64(min(len(ln), len(lc)))) {
			continue
		}
		if d < bestD {
			best, bestD = c, d
		}
	}
	if best != "" {
		return fmt.Sprintf(" (did you mean %q?)", best)
	}
	return ""
}

// ModuleHint suggests a module for an unknown @k8s path. Module paths are
// API group/version, so the short group spelling of a Go import
// ("networking/v1") suggests its group ("networking.k8s.io/v1").
func ModuleHint(path string, modules []string) string {
	if group, version, ok := strings.Cut(path, "/"); ok {
		for _, m := range modules {
			if strings.HasPrefix(m, group+".") && strings.HasSuffix(m, "/"+version) {
				return fmt.Sprintf(" (did you mean %q?)", m)
			}
		}
	}
	return hint(path, modules)
}

// Hint exposes the did-you-mean helper to other packages.
func Hint(name string, candidates []string) string { return hint(name, candidates) }

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func commonPrefix(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}
