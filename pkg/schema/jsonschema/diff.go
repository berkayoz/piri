package jsonschema

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/values"
)

// Level classifies a schema change by the version bump it needs
// (docs/03 "Versioning guidance").
type Level int

const (
	// Compatible changes need a minor bump: an added optional value, a
	// loosened constraint, a new enum value.
	Compatible Level = iota
	// Behavior changes keep values valid but can change what renders,
	// such as a changed default. docs/03 asks for a major bump when the
	// change is significant; only the author can tell.
	Behavior
	// Breaking changes can make valid values invalid: a removed or renamed
	// value, a changed type, a new required value, a tightened constraint.
	Breaking
)

func (l Level) String() string {
	switch l {
	case Breaking:
		return "breaking"
	case Behavior:
		return "behavior"
	}
	return "compatible"
}

// Change is one difference between two values schemas.
type Change struct {
	Path    string // values path, "." for the root
	Message string
	Level   Level
}

func (c Change) String() string {
	return fmt.Sprintf("%s: %s: %s", c.Level, c.Path, c.Message)
}

// Diff compares two exported values schemas (old, then new) and returns the
// changes, sorted by path. It follows local $refs on both sides.
func Diff(oldSchema, newSchema []byte) ([]Change, error) {
	o, err := parse(oldSchema)
	if err != nil {
		return nil, fmt.Errorf("old schema: %v", err)
	}
	n, err := parse(newSchema)
	if err != nil {
		return nil, fmt.Errorf("new schema: %v", err)
	}
	d := &differ{old: o, new: n, seen: map[string]bool{}}
	d.cmp("", "", o.root, n.root)
	sort.SliceStable(d.out, func(i, j int) bool {
		a, b := d.out[i], d.out[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Level != b.Level {
			return a.Level > b.Level
		}
		return a.Message < b.Message
	})
	return d.out, nil
}

// MaxLevel returns the most severe level in changes (Compatible if none).
func MaxLevel(changes []Change) Level {
	l := Compatible
	for _, c := range changes {
		if c.Level > l {
			l = c.Level
		}
	}
	return l
}

type differ struct {
	old, new *doc
	seen     map[string]bool
	out      []Change
}

func (d *differ) add(path, prefix string, l Level, format string, args ...any) {
	d.out = append(d.out, Change{Path: values.DisplayPath(path), Message: prefix + fmt.Sprintf(format, args...), Level: l})
}

// cmp compares the schemas of one value. prefix qualifies messages for
// alternatives ("alternative 2: ").
func (d *differ) cmp(path, prefix string, ov, nv any) {
	o, oref := d.old.resolve(ov)
	n, nref := d.new.resolve(nv)
	if oref != "" && nref != "" {
		// Recursive types: compare each pair of definitions once per path shape.
		key := oref + "|" + nref + "|" + prefix
		if d.seen[key] {
			return
		}
		d.seen[key] = true
		defer delete(d.seen, key)
	}

	ok8s, _ := o["x-piri-k8s-type"].(string)
	nk8s, _ := n["x-piri-k8s-type"].(string)
	if ok8s != nk8s && ok8s != "" && nk8s != "" {
		d.add(path, prefix, Breaking, "type changed from %s to %s", ok8s, nk8s)
		return
	}

	d.cmpTypes(path, prefix, o, n)
	d.cmpEnum(path, prefix, o, n)
	d.cmpBounds(path, prefix, o, n)
	for _, k := range []string{"pattern", "format", "x-piri-format"} {
		os, oOK := o[k].(string)
		ns, nOK := n[k].(string)
		switch {
		case oOK && nOK && os != ns:
			d.add(path, prefix, Breaking, "%s changed from %q to %q", k, os, ns)
		case !oOK && nOK:
			d.add(path, prefix, Breaking, "%s %q added", k, ns)
		case oOK && !nOK:
			d.add(path, prefix, Compatible, "%s %q removed", k, os)
		}
	}
	if o["uniqueItems"] != true && n["uniqueItems"] == true {
		d.add(path, prefix, Breaking, "items must now be unique")
	} else if o["uniqueItems"] == true && n["uniqueItems"] != true {
		d.add(path, prefix, Compatible, "items no longer need to be unique")
	}
	d.cmpDefault(path, prefix, o, n)
	if o["deprecated"] != true && n["deprecated"] == true {
		msg, _ := n["x-piri-deprecated"].(string)
		if msg != "" {
			d.add(path, prefix, Compatible, "deprecated: %s", msg)
		} else {
			d.add(path, prefix, Compatible, "deprecated")
		}
	}
	if o["writeOnly"] != true && n["writeOnly"] == true {
		d.add(path, prefix, Compatible, "now sensitive")
	}

	d.cmpProperties(path, prefix, o, n)
	d.cmpAdditional(path, prefix, o, n)
	if oi, ok := o["items"]; ok {
		if ni, ok := n["items"]; ok {
			d.cmp(path+"[]", prefix, oi, ni)
		} else {
			d.add(path, prefix, Compatible, "items are no longer validated")
		}
	} else if _, ok := n["items"]; ok {
		d.add(path, prefix, Breaking, "items are now validated")
	}
	for _, k := range []string{"anyOf", "oneOf"} {
		d.cmpAlternatives(path, prefix, k, o, n)
	}
	for _, k := range []string{"allOf", "not", "if", "then", "else", "dependentSchemas", "dependentRequired",
		"patternProperties", "prefixItems", "contains", "propertyNames", "unevaluatedProperties", "unevaluatedItems", "multipleOf"} {
		ov, oOK := o[k]
		nv, nOK := n[k]
		switch {
		case oOK && nOK && !equal(ov, nv):
			d.add(path, prefix, Breaking, "%s changed (not compared in detail)", k)
		case !oOK && nOK:
			d.add(path, prefix, Breaking, "%s added", k)
		case oOK && !nOK:
			d.add(path, prefix, Compatible, "%s removed", k)
		}
	}
}

func oneType(n node, t string) (string, bool) {
	for _, x := range types(n) {
		if x == t {
			return x, true
		}
	}
	return "", false
}

func (d *differ) cmpTypes(path, prefix string, o, n node) {
	ot, nt := types(o), types(n)
	switch {
	case ot == nil && nt == nil:
	case ot == nil:
		d.add(path, prefix, Breaking, "now restricted to %s", strings.Join(nt, " or "))
	case nt == nil:
		d.add(path, prefix, Compatible, "no longer restricted to %s", strings.Join(ot, " or "))
	default:
		removed, added := setDiff(ot, nt), setDiff(nt, ot)
		// integer -> number widens; number -> integer narrows.
		if len(removed) == 1 && len(added) == 1 && removed[0] == "integer" && added[0] == "number" {
			d.add(path, prefix, Compatible, "type widened from integer to number")
			return
		}
		if len(removed) > 0 {
			d.add(path, prefix, Breaking, "type changed from %s to %s", strings.Join(ot, " or "), strings.Join(nt, " or "))
		} else if len(added) > 0 {
			d.add(path, prefix, Compatible, "now also accepts %s", strings.Join(added, " or "))
		}
	}
}

func (d *differ) cmpEnum(path, prefix string, o, n node) {
	oe, oOK := enumOf(o)
	ne, nOK := enumOf(n)
	switch {
	case !oOK && !nOK:
	case !oOK:
		d.add(path, prefix, Breaking, "now restricted to %s", reprList(ne))
	case !nOK:
		d.add(path, prefix, Compatible, "no longer restricted to %s", reprList(oe))
	default:
		if r := anyDiff(oe, ne); len(r) > 0 {
			d.add(path, prefix, Breaking, "no longer allows %s", reprList(r))
		}
		if a := anyDiff(ne, oe); len(a) > 0 {
			d.add(path, prefix, Compatible, "now also allows %s", reprList(a))
		}
	}
}

// Lower bounds tighten when raised, upper bounds when lowered.
var lowerBounds = []string{"minimum", "exclusiveMinimum", "minLength", "minItems", "minProperties", "minContains"}
var upperBounds = []string{"maximum", "exclusiveMaximum", "maxLength", "maxItems", "maxProperties", "maxContains"}

func (d *differ) cmpBounds(path, prefix string, o, n node) {
	for _, kws := range [][]string{lowerBounds, upperBounds} {
		lower := kws[0] == "minimum"
		for _, k := range kws {
			of, oOK := num(o[k])
			nf, nOK := num(n[k])
			switch {
			case !oOK && !nOK:
			case !oOK:
				d.add(path, prefix, Breaking, "%s %v added", k, nf)
			case !nOK:
				d.add(path, prefix, Compatible, "%s %v removed", k, of)
			case of != nf:
				tighter := nf > of
				if !lower {
					tighter = nf < of
				}
				l := Compatible
				if tighter {
					l = Breaking
				}
				d.add(path, prefix, l, "%s changed from %v to %v", k, of, nf)
			}
		}
	}
}

func (d *differ) cmpDefault(path, prefix string, o, n node) {
	od, oOK := o["default"]
	nd, nOK := n["default"]
	secret := o["writeOnly"] == true || n["writeOnly"] == true
	switch {
	case !oOK && !nOK:
	case !oOK:
		if secret {
			d.add(path, prefix, Behavior, "default added")
		} else {
			d.add(path, prefix, Behavior, "default %s added", repr(nd))
		}
	case !nOK:
		if secret {
			d.add(path, prefix, Behavior, "default removed")
		} else {
			d.add(path, prefix, Behavior, "default %s removed", repr(od))
		}
	case !equal(od, nd):
		if secret {
			d.add(path, prefix, Behavior, "default changed")
		} else {
			d.add(path, prefix, Behavior, "default changed from %s to %s", repr(od), repr(nd))
		}
	}
}

func (d *differ) cmpProperties(path, prefix string, o, n node) {
	op, np := props(o), props(n)
	if op == nil && np == nil {
		return
	}
	oreq, nreq := requiredSet(o), requiredSet(n)
	var removed, added []string
	for k := range op {
		if _, ok := np[k]; !ok {
			removed = append(removed, k)
		}
	}
	for k := range np {
		if _, ok := op[k]; !ok {
			added = append(added, k)
		}
	}
	sort.Strings(removed)
	sort.Strings(added)
	for _, k := range removed {
		msg := "removed"
		// A rename shows as a removal plus an addition with the same schema.
		of := fingerprint(d.old, op[k])
		for _, a := range added {
			if fingerprint(d.new, np[a]) == of {
				msg = fmt.Sprintf("removed (renamed to %s?)", values.Key("", a))
				break
			}
		}
		d.add(values.Key(path, k), prefix, Breaking, "%s", msg)
	}
	for _, k := range added {
		nn, _ := d.new.resolve(np[k])
		if _, hasDefault := nn["default"]; nreq[k] && !hasDefault {
			d.add(values.Key(path, k), prefix, Breaking, "added as a required value")
		} else {
			d.add(values.Key(path, k), prefix, Compatible, "added")
		}
	}
	keys := make([]string, 0, len(op))
	for k := range op {
		if _, ok := np[k]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		kp := values.Key(path, k)
		if !oreq[k] && nreq[k] {
			d.add(kp, prefix, Breaking, "now required")
		} else if oreq[k] && !nreq[k] {
			d.add(kp, prefix, Compatible, "no longer required")
		}
		d.cmp(kp, prefix, op[k], np[k])
	}
}

// additional returns "open", "closed" or "schema" for additionalProperties.
func additional(n node) (string, any) {
	switch a := n["additionalProperties"].(type) {
	case nil:
		return "open", nil
	case bool:
		if a {
			return "open", nil
		}
		return "closed", nil
	default:
		return "schema", a
	}
}

func (d *differ) cmpAdditional(path, prefix string, o, n node) {
	if _, isObj := oneType(o, "object"); !isObj {
		if _, isObj := oneType(n, "object"); !isObj {
			return
		}
	}
	ok, os := additional(o)
	nk, ns := additional(n)
	switch {
	case ok == nk && ok == "schema":
		d.cmp(path+"[*]", prefix, os, ns)
	case ok == nk:
	case nk == "closed":
		d.add(path, prefix, Breaking, "no longer accepts additional keys")
	case ok == "closed":
		d.add(path, prefix, Compatible, "now accepts additional keys")
	case nk == "schema":
		d.add(path, prefix, Breaking, "additional keys are now validated")
	default:
		d.add(path, prefix, Compatible, "additional keys are no longer validated")
	}
}

func (d *differ) cmpAlternatives(path, prefix, kw string, o, n node) {
	oa, oOK := o[kw].([]any)
	na, nOK := n[kw].([]any)
	switch {
	case !oOK && !nOK:
		return
	case !oOK:
		d.add(path, prefix, Breaking, "%s added", kw)
		return
	case !nOK:
		d.add(path, prefix, Compatible, "%s removed", kw)
		return
	}
	if len(oa) == len(na) {
		for i := range oa {
			d.cmp(path, fmt.Sprintf("%salternative %d: ", prefix, i+1), oa[i], na[i])
		}
		return
	}
	nfp := map[string]bool{}
	for _, a := range na {
		nfp[fingerprint(d.new, a)] = true
	}
	ofp := map[string]bool{}
	for i, a := range oa {
		f := fingerprint(d.old, a)
		ofp[f] = true
		if !nfp[f] {
			d.add(path, prefix, Breaking, "%s alternative %d removed or changed", kw, i+1)
		}
	}
	for i, a := range na {
		if !ofp[fingerprint(d.new, a)] {
			d.add(path, prefix, Compatible, "%s alternative %d added", kw, i+1)
		}
	}
}

// fingerprint is a canonical encoding of a schema with references
// resolved one level, to compare schemas across documents.
func fingerprint(dc *doc, v any) string {
	n, _ := dc.resolve(v)
	s, err := canon.JSON(n)
	if err != nil {
		return fmt.Sprint(n)
	}
	return s
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func equal(a, b any) bool {
	if fa, ok := num(a); ok {
		if fb, ok := num(b); ok {
			return fa == fb
		}
	}
	return reflect.DeepEqual(a, b)
}

func setDiff(a, b []string) []string {
	var out []string
	for _, x := range a {
		found := false
		for _, y := range b {
			if x == y {
				found = true
			}
		}
		if !found {
			out = append(out, x)
		}
	}
	return out
}

func anyDiff(a, b []any) []any {
	var out []any
	for _, x := range a {
		found := false
		for _, y := range b {
			if equal(x, y) {
				found = true
			}
		}
		if !found {
			out = append(out, x)
		}
	}
	return out
}

func repr(v any) string {
	s, err := canon.JSON(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s = strings.TrimSpace(s)
	if len(s) > 80 || strings.Contains(s, "\n") {
		// Keep messages on one line.
		compact := strings.Join(strings.Fields(s), " ")
		if len(compact) > 80 {
			compact = compact[:77] + "..."
		}
		return compact
	}
	return s
}

func reprList(xs []any) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = repr(x)
	}
	return strings.Join(parts, ", ")
}
