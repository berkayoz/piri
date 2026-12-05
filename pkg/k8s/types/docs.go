package types

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"strings"
)

// Docs holds the OpenAPI descriptions of a type and its fields. The type
// bundle leaves descriptions out to stay small; tooling that shows them
// (the language server) loads a separate docs bundle.
//
// For a type, Doc is the type's description and Fields its fields. For a
// field, Doc is the field's description and Fields are the fields of the
// inline object it holds, directly or as list items or map values. Fields
// of a named type (Field.Ref) are in that type's own Docs.
type Docs struct {
	Doc    string           `json:"d,omitempty"`
	Fields map[string]*Docs `json:"f,omitempty"`
}

// Field returns the docs of a field, or nil.
func (d *Docs) Field(name string) *Docs {
	if d == nil {
		return nil
	}
	return d.Fields[name]
}

// Text returns the description, or "" if d is nil.
func (d *Docs) Text() string {
	if d == nil {
		return ""
	}
	return d.Doc
}

// DocBundle holds the docs of every type of a Bundle, keyed like
// Bundle.Types by OpenAPI definition name.
type DocBundle struct {
	KubeVersion string           `json:"kubeVersion"`
	Types       map[string]*Docs `json:"types"`
}

// DocsFromOpenAPI collects the descriptions of an object schema and its
// inline sub-schemas. References aren't followed: their docs are those of
// the referenced definition.
func DocsFromOpenAPI(s map[string]any) *Docs {
	d := &Docs{Doc: description(s)}
	props, _ := s["properties"].(map[string]any)
	for k, v := range props {
		ps, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if fd := fieldDocs(ps); fd != nil {
			if d.Fields == nil {
				d.Fields = map[string]*Docs{}
			}
			d.Fields[k] = fd
		}
	}
	if d.Doc == "" && d.Fields == nil {
		return nil
	}
	return d
}

func fieldDocs(s map[string]any) *Docs {
	d := &Docs{Doc: description(s)}
	if inner := innerObject(s); inner != nil {
		if od := DocsFromOpenAPI(inner); od != nil {
			d.Fields = od.Fields
		}
	}
	if d.Doc == "" && d.Fields == nil {
		return nil
	}
	return d
}

// innerObject returns the inline object schema a property holds: itself,
// its list items or its map values (nested lists and maps included).
func innerObject(s map[string]any) map[string]any {
	for depth := 0; depth < 8 && s != nil; depth++ {
		if refOf(s) != "" {
			return nil
		}
		if s["properties"] != nil {
			return s
		}
		next, _ := s["items"].(map[string]any)
		if next == nil {
			next, _ = s["additionalProperties"].(map[string]any)
		}
		s = next
	}
	return nil
}

func description(s map[string]any) string {
	d, _ := s["description"].(string)
	return strings.TrimSpace(d)
}

// DecodeDocs parses a gzipped JSON docs bundle.
func DecodeDocs(r io.Reader) (*DocBundle, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	var b DocBundle
	if err := json.NewDecoder(zr).Decode(&b); err != nil {
		return nil, err
	}
	return &b, nil
}

// EncodeDocs writes the docs bundle as deterministic gzipped JSON.
func EncodeDocs(w io.Writer, b *DocBundle) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(b); err != nil {
		return err
	}
	zw, _ := gzip.NewWriterLevel(w, gzip.BestCompression)
	if _, err := zw.Write(buf.Bytes()); err != nil {
		return err
	}
	return zw.Close()
}
