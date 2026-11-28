package schema

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	jsv "github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"piri.dev/piri/pkg/render/canon"
	"piri.dev/piri/pkg/values"
)

// jsonInfo is attached to the root of a schema read from values.schema.json.
type jsonInfo struct {
	// canonical is the document, canonically encoded (what ExportJSON returns).
	canonical []byte
	// validator checks the keywords the conversion doesn't model (allOf,
	// not, if/then/else, ...). nil when the conversion covers everything.
	validator *jsv.Schema
}

// fullKey is where the residual document keeps a copy of the original, for
// subschemas that must be validated in full (docs/05 "used directly").
const fullKey = "piri-full"

// FromJSON reads a values.schema.json document (docs/05 "JSON Schema
// export": the JSON Schema is used directly and `default` keywords supply
// defaults). The document is converted into a Schema, so values get the
// same merging, defaults, strictness and error reporting as schema.star.
// Keywords the conversion doesn't model are checked by a full JSON Schema
// validator on the final values.
//
// Rules where JSON Schema and piri differ:
//   - Objects with properties and no additionalProperties are closed
//     (docs/05 "Strictness"), unless an applicator (allOf, anyOf, oneOf,
//     if/then/else, dependentSchemas) or patternProperties/
//     unevaluatedProperties can add properties.
//   - An object property that isn't required is still present, built from
//     its defaults (like a schema.star s.object), unless it has
//     "x-piri-optional": true. Other properties that aren't required and
//     have no default are optional (None when unset).
//   - "format" is an annotation, as in JSON Schema 2020-12; piri's own
//     formats are read from "x-piri-format".
//   - Only local references ("#/...") are supported, and not recursive ones.
func FromJSON(file string, data []byte) (*Schema, error) {
	order := map[string][]string{}
	doc, err := values.ParseJSONOrdered(data, "", order)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	rm, ok := doc.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: the schema must be a JSON object", file)
	}
	c := &converter{file: file, doc: doc, order: order}
	root, residual, err := c.convert(rm, "", "")
	if err != nil {
		return nil, err
	}
	if root.Kind != Object || root.json != nil {
		return nil, fmt.Errorf("%s: the top-level schema must be an object (\"type\": \"object\")", file)
	}
	// Residualize every definition, so references from the residual
	// document find stripped definitions.
	for _, defsKey := range []string{"$defs", "definitions"} {
		defs, ok := rm[defsKey].(map[string]any)
		if !ok {
			continue
		}
		rdefs := map[string]any{}
		for _, k := range sortedKeys(defs) {
			vp := values.Key(values.Key("", defsKey), k)
			ptr := "/" + escapePointer(defsKey) + "/" + escapePointer(k)
			_, r, err := c.convertAny(defs[k], vp, ptr)
			if err != nil {
				return nil, err
			}
			rdefs[k] = r
		}
		if defsKey == "$defs" {
			rdefs[fullKey] = nil // set below
		}
		residual.(map[string]any)[defsKey] = rdefs
	}
	canonical, err := canon.JSON(doc)
	if err != nil {
		return nil, err
	}
	info := &jsonInfo{canonical: []byte(canonical)}
	if c.needsValidator {
		rdoc := residual.(map[string]any)
		rdefs, _ := rdoc["$defs"].(map[string]any)
		if rdefs == nil {
			rdefs = map[string]any{}
			rdoc["$defs"] = rdefs
		}
		full := rewriteRefs(values.DeepCopy(doc), "/$defs/"+fullKey).(map[string]any)
		delete(full, "$schema")
		delete(full, "$id")
		rdefs[fullKey] = full
		if info.validator, err = compileJSON(file, rdoc); err != nil {
			return nil, err
		}
	} else if rdefs, ok := residual.(map[string]any)["$defs"].(map[string]any); ok {
		delete(rdefs, fullKey)
	}
	root.json = info
	return root, nil
}

func compileJSON(file string, doc map[string]any) (*jsv.Schema, error) {
	c := jsv.NewCompiler()
	c.DefaultDraft(jsv.Draft2020)
	c.UseLoader(noLoader{})
	const url = "piri:///values.schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	s, err := c.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	return s, nil
}

// noLoader refuses every remote schema: rendering must not read the network
// or the file system (docs/11 "Sandbox guarantees").
type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("remote schema %s is not allowed; only local references (#/...) are supported", url)
}

type converter struct {
	file           string
	doc            any
	order          map[string][]string
	needsValidator bool
	stack          []string // $ref pointers being converted, for cycles
	k8sDepth       int      // > 0 inside an x-piri-k8s-type value
}

func (c *converter) errorf(ptr, format string, args ...any) error {
	if ptr == "" {
		ptr = "/"
	}
	return fmt.Errorf("%s: %s: %s", c.file, ptr, fmt.Sprintf(format, args...))
}

// annotation keywords are kept by the conversion (or ignored) and never
// need the validator.
var annotations = map[string]bool{
	"$schema": true, "$id": true, "$comment": true, "$anchor": true, "$vocabulary": true,
	"title": true, "description": true, "default": true, "deprecated": true,
	"examples": true, "readOnly": true, "writeOnly": true, "format": true,
	"contentEncoding": true, "contentMediaType": true, "$defs": true, "definitions": true,
}

// unconverted applicators are validated in full, with the original subschemas.
var applicators = []string{"allOf", "not", "if", "then", "else", "dependentSchemas", "patternProperties",
	"unevaluatedProperties", "unevaluatedItems", "prefixItems", "contains", "propertyNames", "additionalItems"}

// opensObject lists keywords that can allow properties not in "properties".
var opensObject = []string{"allOf", "anyOf", "oneOf", "if", "then", "else", "dependentSchemas", "patternProperties", "unevaluatedProperties"}

func (c *converter) convertAny(v any, vpath, ptr string) (*Schema, any, error) {
	switch x := v.(type) {
	case bool:
		if !x {
			c.needsValidator = true
			return &Schema{Kind: Any}, false, nil
		}
		return &Schema{Kind: Any}, true, nil
	case map[string]any:
		return c.convert(x, vpath, ptr)
	}
	return nil, nil, c.errorf(ptr, "a schema must be an object or a boolean, got %s", typeName(v))
}

// convert returns the Schema for a JSON Schema node, and the residual node:
// the same node without the keywords the Schema models, for the validator.
func (c *converter) convert(n map[string]any, vpath, ptr string) (*Schema, any, error) {
	for _, k := range []string{"$dynamicRef", "$recursiveRef"} {
		if _, ok := n[k]; ok {
			return nil, nil, c.errorf(ptr, "%s is not supported", k)
		}
	}
	if _, ok := n[KeyK8sType]; ok {
		// Kubernetes types: an absent object stays absent.
		c.k8sDepth++
		defer func() { c.k8sDepth-- }()
	}
	if ref, ok := n["$ref"]; ok {
		return c.convertRef(n, ref, vpath, ptr)
	}
	res := map[string]any{}
	s := &Schema{}

	var types []string
	switch t := n["type"].(type) {
	case nil:
	case string:
		types = []string{t}
	case []any:
		for _, e := range t {
			if str, ok := e.(string); ok {
				types = append(types, str)
			}
		}
	default:
		return nil, nil, c.errorf(ptr, "type must be a string or a list of strings")
	}
	var nonNull []string
	for _, t := range types {
		if t != "null" {
			nonNull = append(nonNull, t)
		}
	}
	_, hasProps := n["properties"]
	_, hasItems := n["items"]
	_, hasAdditional := n["additionalProperties"]
	enum, hasEnum := n["enum"].([]any)
	if cv, ok := n["const"]; ok {
		enum, hasEnum = []any{cv}, true
	}
	alts, _ := n["anyOf"].([]any)
	altKey := "anyOf"
	if o, ok := n["oneOf"].([]any); ok {
		alts, altKey = o, "oneOf"
	}

	switch {
	case hasEnum && allScalars(enum):
		s.Kind = Enum
		s.EnumValues = enum
	case len(nonNull) > 1:
		// One alternative per type, each with this node's keywords.
		s.Kind = OneOf
		var ralts []any
		for _, t := range nonNull {
			cp := copyMap(n)
			cp["type"] = t
			delete(cp, "default")
			alt, r, err := c.convert(cp, vpath, ptr)
			if err != nil {
				return nil, nil, err
			}
			s.Alternatives = append(s.Alternatives, alt)
			ralts = append(ralts, r)
		}
		res["anyOf"] = ralts
	case len(nonNull) == 1:
		switch nonNull[0] {
		case "string":
			s.Kind = String
		case "integer":
			s.Kind = Int
		case "number":
			s.Kind = Number
		case "boolean":
			s.Kind = Bool
		case "array":
			s.Kind = List
		case "object":
			s.Kind = Object
		default:
			return nil, nil, c.errorf(ptr, "unknown type %q", nonNull[0])
		}
	case len(types) > 0: // only "null"
		s.Kind = Any
	case alts != nil && !hasProps && !hasItems && !hasAdditional:
		s.Kind = OneOf
	case hasProps || hasAdditional || n["required"] != nil:
		s.Kind = Object
	case hasItems:
		s.Kind = List
	default:
		s.Kind = Any
	}
	if hasEnum && s.Kind != Enum {
		res["enum"] = enum
		c.needsValidator = true
	}

	modeled := map[string]bool{"type": true, "enum": true, "const": true}
	switch s.Kind {
	case String:
		var err error
		if s.MinLen, err = c.intKw(n, "minLength", ptr); err != nil {
			return nil, nil, err
		}
		if s.MaxLen, err = c.intKw(n, "maxLength", ptr); err != nil {
			return nil, nil, err
		}
		if p, ok := n["pattern"].(string); ok {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, nil, c.errorf(ptr, "pattern %q: %v (patterns use Go regular expression syntax, RE2)", p, err)
			}
			s.Pattern = re
		}
		if f, ok := n[KeyFormat].(string); ok {
			if !knownFormat(f) {
				return nil, nil, c.errorf(ptr, "unknown %s %q (supported: %s)", KeyFormat, f, strings.Join(Formats(), ", "))
			}
			s.Format = f
		}
		modeled["minLength"], modeled["maxLength"], modeled["pattern"] = true, true, true
	case Int, Number:
		var err error
		if s.Min, err = c.numKw(n, "minimum", ptr); err != nil {
			return nil, nil, err
		}
		if s.Max, err = c.numKw(n, "maximum", ptr); err != nil {
			return nil, nil, err
		}
		modeled["minimum"], modeled["maximum"] = true, true
	case List:
		var err error
		if s.MinItems, err = c.intKw(n, "minItems", ptr); err != nil {
			return nil, nil, err
		}
		if s.MaxItems, err = c.intKw(n, "maxItems", ptr); err != nil {
			return nil, nil, err
		}
		s.Unique, _ = n["uniqueItems"].(bool)
		modeled["minItems"], modeled["maxItems"], modeled["uniqueItems"] = true, true, true
		s.Items = &Schema{Kind: Any}
		switch it := n["items"].(type) {
		case map[string]any, bool:
			item, r, err := c.convertAny(it, values.Key(vpath, "items"), ptr+"/items")
			if err != nil {
				return nil, nil, err
			}
			s.Items, res["items"] = item, r
			modeled["items"] = true
		}
	case Object:
		if err := c.object(s, n, res, modeled, vpath, ptr); err != nil {
			return nil, nil, err
		}
	case OneOf:
		if len(s.Alternatives) == 0 {
			var ralts []any
			for i, a := range alts {
				alt, r, err := c.convertAny(a, values.Index(values.Key(vpath, altKey), i), fmt.Sprintf("%s/%s/%d", ptr, altKey, i))
				if err != nil {
					return nil, nil, err
				}
				s.Alternatives = append(s.Alternatives, alt)
				ralts = append(ralts, r)
			}
			modeled[altKey] = true
			if altKey == "oneOf" {
				// piri takes the first match; oneOf also needs exactly one.
				res["oneOf"] = c.full(alts, ptr+"/oneOf")
				c.needsValidator = true
			} else {
				res["anyOf"] = ralts
			}
		}
	}
	if err := c.common(s, n, vpath, ptr); err != nil {
		return nil, nil, err
	}

	// Everything not modeled stays in the residual node.
	for _, k := range sortedKeys(n) {
		if modeled[k] || annotations[k] || strings.HasPrefix(k, "x-") {
			continue
		}
		if _, done := res[k]; done {
			continue
		}
		res[k] = c.full(n[k], ptr+"/"+escapePointer(k))
		c.needsValidator = true
	}
	return s, res, nil
}

// full returns an unconverted subtree for the residual document, with its
// references pointing at the full copy of the original document.
func (c *converter) full(v any, ptr string) any {
	return rewriteRefs(values.DeepCopy(v), "/$defs/"+fullKey)
}

func (c *converter) object(s *Schema, n, res map[string]any, modeled map[string]bool, vpath, ptr string) error {
	modeled["properties"], modeled["required"] = true, true
	req := map[string]bool{}
	if rl, ok := n["required"].([]any); ok {
		for _, r := range rl {
			if k, ok := r.(string); ok {
				req[k] = true
			}
		}
	}
	props, _ := n["properties"].(map[string]any)
	ppath := values.Key(vpath, "properties")
	s.Fields = map[string]*Schema{}
	rprops := map[string]any{}
	for _, k := range values.OrderedKeys(props, c.order[ppath]) {
		f, r, err := c.convertAny(props[k], values.Key(ppath, k), ptr+"/properties/"+escapePointer(k))
		if err != nil {
			return err
		}
		pm, _ := props[k].(map[string]any)
		optional := pm != nil && pm[KeyOptional] == true
		switch {
		case f.HasDefault:
		case req[k]:
			f.Optional = false
		case f.Kind == Object && !optional && c.k8sDepth == 0:
			f.Optional = false // built from its defaults
		default:
			f.Optional = true
		}
		s.Fields[k] = f
		s.FieldOrder = append(s.FieldOrder, k)
		rprops[k] = r
		delete(req, k)
	}
	if len(rprops) > 0 {
		res["properties"] = rprops
	}
	if len(req) > 0 {
		// Required names without a property schema: the validator checks them.
		var names []string
		for k := range req {
			names = append(names, k)
		}
		sort.Strings(names)
		res["required"] = stringsToAny(names)
		c.needsValidator = true
	}
	opened := false
	for _, k := range opensObject {
		if _, ok := n[k]; ok {
			opened = true
		}
	}
	switch ap := n["additionalProperties"].(type) {
	case nil:
		// Closed, unless something else can add properties. An object with
		// no properties at all is free-form.
		s.Additional = opened || props == nil
		if props == nil && !opened {
			s.Kind, s.Items = Map, &Schema{Kind: Any}
			s.Fields, s.FieldOrder = nil, nil
		}
	case bool:
		s.Additional = ap
		modeled["additionalProperties"] = true
	case map[string]any:
		item, r, err := c.convertAny(ap, values.Key(vpath, "additionalProperties"), ptr+"/additionalProperties")
		if err != nil {
			return err
		}
		if props == nil {
			s.Kind, s.Items = Map, item
			s.Fields, s.FieldOrder = nil, nil
			res["additionalProperties"] = r
		} else {
			// Extra keys are allowed; the validator checks their schema.
			s.Additional = true
			res["additionalProperties"] = c.full(ap, ptr+"/additionalProperties")
			c.needsValidator = true
		}
		modeled["additionalProperties"] = true
	default:
		return c.errorf(ptr, "additionalProperties must be a boolean or a schema")
	}
	return nil
}

// common reads the keywords every Schema has.
func (c *converter) common(s *Schema, n map[string]any, vpath, ptr string) error {
	if d, ok := n["description"].(string); ok {
		s.Doc = d
	} else if t, ok := n["title"].(string); ok {
		s.Doc = t
	}
	if d, ok := n[KeyDeprecated].(string); ok && d != "" {
		s.Deprecated = d
	} else if n["deprecated"] == true {
		s.Deprecated = "this value is deprecated"
	}
	if n["writeOnly"] == true || n[KeySensitive] == true {
		s.Sensitive = true
	}
	if n[KeyOptional] == true {
		s.Optional = true
	}
	if ex, ok := n["examples"].([]any); ok {
		s.Examples = ex
	}
	if dv, ok := n["default"]; ok && dv != nil {
		s.Optional = false
		probe := *s
		vals := values.New()
		vals.Data = map[string]any{"v": dv}
		res := Apply(&Schema{Kind: Object, Fields: map[string]*Schema{"v": &probe}, FieldOrder: []string{"v"}}, vals)
		if len(res.Errors) > 0 {
			msg := res.Errors[0].Message
			if p := strings.TrimPrefix(res.Errors[0].Path, ".v"); p != "" {
				msg = p + ": " + msg
			}
			return c.errorf(ptr, "invalid default: %s", msg)
		}
		s.Default, s.HasDefault = res.Data["v"], true
		s.DefaultOrder = map[string][]string{}
		values.CopyOrder(s.DefaultOrder, c.order, values.Key(vpath, "default"), "")
	}
	return nil
}

func (c *converter) convertRef(n map[string]any, ref any, vpath, ptr string) (*Schema, any, error) {
	r, ok := ref.(string)
	if !ok || (r != "#" && !strings.HasPrefix(r, "#/")) {
		return nil, nil, c.errorf(ptr, "$ref %v: only local references (#/...) are supported", ref)
	}
	target := r[1:]
	for _, p := range c.stack {
		if p == target {
			return nil, nil, c.errorf(ptr, "recursive $ref %s is not supported", r)
		}
	}
	tv, tpath, err := c.lookup(target)
	if err != nil {
		return nil, nil, c.errorf(ptr, "$ref %s: %v", r, err)
	}
	c.stack = append(c.stack, target)
	s, _, err := c.convertAny(tv, tpath, target)
	c.stack = c.stack[:len(c.stack)-1]
	if err != nil {
		return nil, nil, err
	}
	cp := *s
	if err := c.common(&cp, n, vpath, ptr); err != nil {
		return nil, nil, err
	}
	res := map[string]any{"$ref": r}
	for _, k := range sortedKeys(n) {
		if k == "$ref" || annotations[k] || strings.HasPrefix(k, "x-") {
			continue
		}
		res[k] = c.full(n[k], ptr+"/"+escapePointer(k))
		c.needsValidator = true
	}
	return &cp, res, nil
}

// lookup resolves a JSON Pointer in the document and returns the value and
// its values path (for key order).
func (c *converter) lookup(ptr string) (any, string, error) {
	cur, vpath := c.doc, ""
	if ptr == "" {
		return cur, vpath, nil
	}
	for _, tok := range strings.Split(ptr[1:], "/") {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		switch x := cur.(type) {
		case map[string]any:
			v, ok := x[tok]
			if !ok {
				return nil, "", fmt.Errorf("%q not found", tok)
			}
			cur, vpath = v, values.Key(vpath, tok)
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(x) {
				return nil, "", fmt.Errorf("index %q out of range", tok)
			}
			cur, vpath = x[i], values.Index(vpath, i)
		default:
			return nil, "", fmt.Errorf("%q not found", tok)
		}
	}
	return cur, vpath, nil
}

func (c *converter) intKw(n map[string]any, k, ptr string) (*int, error) {
	v, ok := n[k]
	if !ok {
		return nil, nil
	}
	i, ok := v.(int64)
	if !ok || i < 0 {
		return nil, c.errorf(ptr, "%s must be a non-negative integer", k)
	}
	x := int(i)
	return &x, nil
}

func (c *converter) numKw(n map[string]any, k, ptr string) (*float64, error) {
	switch v := n[k].(type) {
	case nil:
		return nil, nil
	case int64:
		f := float64(v)
		return &f, nil
	case float64:
		return &v, nil
	}
	return nil, c.errorf(ptr, "%s must be a number", k)
}

func allScalars(xs []any) bool {
	for _, x := range xs {
		switch x.(type) {
		case string, int64, float64, bool:
		default:
			return false
		}
	}
	return len(xs) > 0
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func decodeJSON(b []byte) (any, error) { return values.FromJSON(b) }

var printer = message.NewPrinter(language.English)

// validateJSON runs the full validator on a value at path and reports the
// errors that native validation didn't already report at or above it.
func (a *applier) validateJSON(info *jsonInfo, v any, path string, nativeErrs []Problem) {
	err := info.validator.Validate(v)
	if err == nil {
		return
	}
	ve, ok := err.(*jsv.ValidationError)
	if !ok {
		a.problem(path, "%v", err)
		return
	}
	seen := map[string]bool{}
	var leaves func(*jsv.ValidationError)
	leaves = func(e *jsv.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				leaves(c)
			}
			return
		}
		p := instancePath(v, path, e.InstanceLocation)
		for _, ne := range nativeErrs {
			if underOrEqual(p, ne.Path) {
				return
			}
		}
		msg := e.ErrorKind.LocalizedString(printer)
		if seen[p+"\x00"+msg] {
			return
		}
		seen[p+"\x00"+msg] = true
		a.problem(p, "%s", msg)
	}
	leaves(ve)
}

func underOrEqual(p, base string) bool {
	return p == base || strings.HasPrefix(p, base+".") || strings.HasPrefix(p, base+"[")
}

// instancePath converts a validator instance location to a piri path.
func instancePath(v any, base string, loc []string) string {
	p, cur := base, v
	for _, tok := range loc {
		switch x := cur.(type) {
		case []any:
			i, _ := strconv.Atoi(tok)
			p = values.Index(p, i)
			if i >= 0 && i < len(x) {
				cur = x[i]
			} else {
				cur = nil
			}
		case map[string]any:
			p, cur = values.Key(p, tok), x[tok]
		default:
			p, cur = values.Key(p, tok), nil
		}
	}
	return p
}

// IsJSON reports whether the schema was read from values.schema.json.
func (s *Schema) IsJSON() bool { return s.json != nil }
