package values

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// MarshalOrderedJSON encodes the values as JSON with every map's keys in
// source order, so a stored copy (release revisions) renders the same as
// the original when read back with ParseStored. nil markers are kept as
// null.
func (v *Values) MarshalOrderedJSON() ([]byte, error) {
	var buf bytes.Buffer
	if err := writeOrdered(&buf, v.Data, "", v.Order); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeOrdered(buf *bytes.Buffer, x any, path string, order map[string][]string) error {
	switch t := x.(type) {
	case map[string]any:
		buf.WriteByte('{')
		for i, k := range OrderedKeys(t, order[path]) {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeOrdered(buf, t[k], Key(path, k), order); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeOrdered(buf, e, Index(path, i), order); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Errorf("%s: %v", DisplayPath(path), err)
		}
		buf.Write(b)
	}
	return nil
}

// ParseStored reads values written by MarshalOrderedJSON as one values
// layer, keeping key order and null markers. Provenance names `from`.
func ParseStored(data []byte, from string) (*Values, error) {
	v := New()
	if len(bytes.TrimSpace(data)) == 0 || string(bytes.TrimSpace(data)) == "null" {
		return v, nil
	}
	x, err := ParseJSONOrdered(data, "", v.Order)
	if err != nil {
		return nil, err
	}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("stored values are not an object")
	}
	v.Data = m
	v.Prov[""] = Source{Flag: from}
	return v, nil
}
