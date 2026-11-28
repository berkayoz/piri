package helmcompat

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"helm.sh/helm/v4/pkg/chart/common"
	chart "helm.sh/helm/v4/pkg/chart/v2"
)

// validateSchemas checks coalesced values against the chart's
// values.schema.json and those of its subcharts, as Helm does, with the
// standard JSON Schema semantics Helm uses (objects are open unless the
// schema closes them). Unlike Helm, it never loads a $ref from the
// network or the filesystem, since rendering is sandboxed: such references
// accept anything, with a warning.
func validateSchemas(ch *chart.Chart, vals common.Values) ([]string, error) {
	var warnings []string
	var problems []string
	var walk func(ch *chart.Chart, vals map[string]any)
	walk = func(ch *chart.Chart, vals map[string]any) {
		if len(ch.Schema) > 0 {
			ws, err := validateOne(ch.Schema, vals)
			for _, w := range ws {
				warnings = append(warnings, fmt.Sprintf("Helm chart %s: %s", ch.Name(), w))
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s:\n%s", ch.ChartFullPath(), err))
			}
		}
		for _, sub := range ch.Dependencies() {
			raw, ok := vals[sub.Name()]
			if !ok || raw == nil {
				continue
			}
			sv, ok := raw.(map[string]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: values must be an object, got %T", sub.ChartFullPath(), raw))
				continue
			}
			walk(sub, sv)
		}
	}
	walk(ch, vals)
	if len(problems) > 0 {
		return warnings, fmt.Errorf("values don't match the values.schema.json of the chart:\n%s", strings.Join(problems, "\n"))
	}
	return warnings, nil
}

// permissive answers external references with an accept-anything schema
// and records them.
type permissive struct{ refs map[string]bool }

func (p *permissive) Load(url string) (any, error) {
	p.refs[url] = true
	return true, nil
}

func validateOne(schemaJSON []byte, vals map[string]any) ([]string, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
	if err != nil {
		return nil, fmt.Errorf("values.schema.json: %v", err)
	}
	ext := &permissive{refs: map[string]bool{}}
	c := jsonschema.NewCompiler()
	c.UseLoader(jsonschema.SchemeURLLoader{"file": ext, "http": ext, "https": ext, "urn": ext})
	const url = "file:///values.schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("values.schema.json: %v", err)
	}
	delete(ext.refs, url)
	sch, err := c.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("values.schema.json: %v", err)
	}
	var warnings []string
	if len(ext.refs) > 0 {
		var refs []string
		for r := range ext.refs {
			refs = append(refs, r)
		}
		sort.Strings(refs)
		warnings = append(warnings, fmt.Sprintf("values.schema.json references %s, which piri doesn't load (rendering never reads the network or files outside the chart); those parts of the schema accept any value", strings.Join(refs, ", ")))
	}
	if err := sch.Validate(toJSONValues(vals)); err != nil {
		return warnings, err
	}
	return warnings, nil
}

// toJSONValues converts values to the types the validator expects
// (numbers as float64 or json.Number-compatible int64 are both accepted;
// nested common.Values become plain maps).
func toJSONValues(v any) any {
	switch x := v.(type) {
	case common.Values:
		return toJSONValues(map[string]any(x))
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = toJSONValues(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toJSONValues(e)
		}
		return out
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case uint64:
		return float64(x)
	case float32:
		return float64(x)
	}
	return v
}
