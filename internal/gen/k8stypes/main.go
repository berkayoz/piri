// Command k8stypes compiles the Kubernetes OpenAPI v3 spec into piri's compact
// type bundle (pkg/k8s/types/data/<minor>.json.gz).
//
// Usage:
//
//	go run ./internal/gen/k8stypes -tag v1.31.0 -out pkg/k8s/types/data/1.31.json.gz
//	go run ./internal/gen/k8stypes -spec-dir ./openapi -tag v1.31.0 -out ...
//
// With -spec-dir the files are read locally; otherwise they are downloaded from
// github.com/kubernetes/kubernetes at -tag.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"piri.dev/piri/pkg/k8s/types"
)

var (
	specFileRe = regexp.MustCompile(`^(api__v1|apis__[^_]+__v[0-9a-z]+)_openapi\.json$`)
	versionRe  = regexp.MustCompile(`^v[0-9]+((alpha|beta)[0-9]+)?$`)
)

// Definitions that map to scalar or special field kinds instead of objects.
var special = map[string]*types.Field{
	"io.k8s.apimachinery.pkg.api.resource.Quantity":                                         {Kind: types.KindQuantity},
	"io.k8s.apimachinery.pkg.util.intstr.IntOrString":                                       {Kind: types.KindIntOrString},
	"io.k8s.apimachinery.pkg.apis.meta.v1.Time":                                             {Kind: types.KindString, Format: "date-time"},
	"io.k8s.apimachinery.pkg.apis.meta.v1.MicroTime":                                        {Kind: types.KindString, Format: "date-time"},
	"io.k8s.apimachinery.pkg.runtime.RawExtension":                                          {Kind: types.KindAny},
	"io.k8s.apimachinery.pkg.apis.meta.v1.FieldsV1":                                         {Kind: types.KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSON":                         {Kind: types.KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaPropsOrArray":       {Kind: types.KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaPropsOrBool":        {Kind: types.KindAny},
	"io.k8s.apiextensions-apiserver.pkg.apis.apiextensions.v1.JSONSchemaPropsOrStringArray": {Kind: types.KindAny},
}

type schema map[string]any

type spec struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

func main() {
	specDir := flag.String("spec-dir", "", "directory with *_openapi.json files (default: download)")
	tag := flag.String("tag", "", "Kubernetes release tag, e.g. v1.31.0 (required)")
	out := flag.String("out", "", "output file (required)")
	flag.Parse()
	if *tag == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}

	files, err := readSpecs(*specDir, *tag)
	if err != nil {
		log.Fatal(err)
	}

	defs := map[string]schema{}
	var resources []types.Resource
	seenRes := map[string]bool{}
	for _, name := range sortedKeys(files) {
		var s spec
		if err := json.Unmarshal(files[name], &s); err != nil {
			log.Fatalf("%s: %v", name, err)
		}
		for k, v := range s.Components.Schemas {
			defs[k] = v
		}
		for path, ops := range s.Paths {
			if strings.Contains(path, "{name}") || strings.Contains(path, "/watch/") {
				continue
			}
			post, ok := ops["post"]
			if !ok {
				continue
			}
			var op struct {
				Action string     `json:"x-kubernetes-action"`
				GVK    *types.GVK `json:"x-kubernetes-group-version-kind"`
			}
			if err := json.Unmarshal(post, &op); err != nil || op.GVK == nil || op.Action != "post" {
				continue
			}
			key := op.GVK.String()
			if seenRes[key] {
				continue
			}
			seenRes[key] = true
			resources = append(resources, types.Resource{
				GVK:        *op.GVK,
				Plural:     path[strings.LastIndex(path, "/")+1:],
				Namespaced: strings.Contains(path, "{namespace}"),
			})
		}
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].String() < resources[j].String() })

	b := &types.Bundle{
		KubeVersion: strings.TrimPrefix(*tag, "v"),
		Types:       map[string]*types.TypeDef{},
		Resources:   resources,
	}
	exported := map[string]string{}
	for _, name := range sortedKeys(defs) {
		if special[name] != nil {
			continue
		}
		s := defs[name]
		if typ, _ := s["type"].(string); typ != "" && typ != "object" {
			continue // scalar alias; inlined at use sites
		}
		td := objectDef(s, defs)
		td.Name, td.Module = moduleOf(name)
		if td.Module != "" {
			key := td.Module + "." + td.Name
			if prev, dup := exported[key]; dup {
				log.Fatalf("export collision %s: %s and %s", key, prev, name)
			}
			exported[key] = name
		}
		if gvks, ok := s["x-kubernetes-group-version-kind"].([]any); ok && len(gvks) == 1 {
			g := gvks[0].(map[string]any)
			td.GVK = &types.GVK{Group: g["group"].(string), Version: g["version"].(string), Kind: g["kind"].(string)}
		}
		b.Types[name] = td
	}

	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		log.Fatal(err)
	}
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	if err := types.Encode(f, b); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(os.Stderr, "wrote %s: %d types, %d resources\n", *out, len(b.Types), len(b.Resources))
}

func moduleOf(def string) (name, module string) {
	parts := strings.Split(def, ".")
	name = parts[len(parts)-1]
	if len(parts) >= 3 && versionRe.MatchString(parts[len(parts)-2]) {
		module = parts[len(parts)-3] + "/" + parts[len(parts)-2]
	}
	return name, module
}

func objectDef(s schema, defs map[string]schema) *types.TypeDef {
	td := &types.TypeDef{}
	if b, _ := s["x-kubernetes-preserve-unknown-fields"].(bool); b {
		td.Open = true
	}
	props, _ := s["properties"].(map[string]any)
	if len(props) > 0 {
		td.Fields = map[string]*types.Field{}
		for k, v := range props {
			td.Fields[k] = fieldOf(v.(map[string]any), defs)
		}
	}
	if req, ok := s["required"].([]any); ok {
		for _, r := range req {
			td.Required = append(td.Required, r.(string))
		}
		sort.Strings(td.Required)
	}
	return td
}

func refOf(s schema) string {
	if r, ok := s["$ref"].(string); ok {
		return strings.TrimPrefix(r, "#/components/schemas/")
	}
	if all, ok := s["allOf"].([]any); ok && len(all) == 1 {
		return refOf(all[0].(map[string]any))
	}
	return ""
}

func fieldOf(s schema, defs map[string]schema) *types.Field {
	if ref := refOf(s); ref != "" {
		if sp := special[ref]; sp != nil {
			c := *sp
			return &c
		}
		target := defs[ref]
		if typ, _ := target["type"].(string); typ != "" && typ != "object" {
			return fieldOf(target, defs)
		}
		if target["properties"] == nil && target["additionalProperties"] == nil {
			return &types.Field{Kind: types.KindAny}
		}
		return &types.Field{Kind: types.KindObject, Ref: ref}
	}
	if b, _ := s["x-kubernetes-int-or-string"].(bool); b {
		return &types.Field{Kind: types.KindIntOrString}
	}
	if f, _ := s["format"].(string); f == "int-or-string" {
		return &types.Field{Kind: types.KindIntOrString}
	}
	f := &types.Field{}
	if fm, ok := s["format"].(string); ok {
		f.Format = fm
	}
	if enum, ok := s["enum"].([]any); ok {
		for _, e := range enum {
			if str, ok := e.(string); ok {
				f.Enum = append(f.Enum, str)
			}
		}
	}
	typ, _ := s["type"].(string)
	switch typ {
	case "string", "integer", "number", "boolean":
		f.Kind = typ
	case "array":
		f.Kind = types.KindArray
		if items, ok := s["items"].(map[string]any); ok {
			f.Items = fieldOf(items, defs)
		} else {
			f.Items = &types.Field{Kind: types.KindAny}
		}
	case "object", "":
		switch {
		case s["properties"] != nil:
			f.Kind = types.KindObject
			f.Obj = objectDef(s, defs)
		case s["additionalProperties"] != nil:
			f.Kind = types.KindMap
			if ap, ok := s["additionalProperties"].(map[string]any); ok {
				f.Items = fieldOf(ap, defs)
			} else {
				f.Items = &types.Field{Kind: types.KindAny}
			}
		default:
			f.Kind = types.KindAny
		}
	default:
		f.Kind = types.KindAny
	}
	return f
}

func readSpecs(dir, tag string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if dir != "" {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if !specFileRe.MatchString(e.Name()) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return nil, err
			}
			out[e.Name()] = data
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no spec files in %s", dir)
		}
		return out, nil
	}
	listURL := "https://api.github.com/repos/kubernetes/kubernetes/contents/api/openapi-spec/v3?ref=" + tag
	data, err := get(listURL)
	if err != nil {
		return nil, err
	}
	var list []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("listing specs: %w", err)
	}
	for _, e := range list {
		if !specFileRe.MatchString(e.Name) {
			continue
		}
		u := "https://raw.githubusercontent.com/kubernetes/kubernetes/" + tag + "/api/openapi-spec/v3/" + e.Name
		data, err := get(u)
		if err != nil {
			return nil, err
		}
		out[e.Name] = data
	}
	return out, nil
}

func get(url string) ([]byte, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
