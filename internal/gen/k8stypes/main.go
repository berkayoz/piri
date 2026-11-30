// Command k8stypes compiles the Kubernetes OpenAPI v3 spec into piri's compact
// type bundle (pkg/k8s/kubedata/<minor>.json.gz) and, with -docs-out, the
// matching field docs bundle (pkg/k8s/kubedocs/<minor>.json.gz) that only
// the language server embeds.
//
// Usage:
//
//	go run ./internal/gen/k8stypes -tag v1.34.0 -out pkg/k8s/kubedata/1.34.json.gz \
//		-docs-out pkg/k8s/kubedocs/1.34.json.gz
//	go run ./internal/gen/k8stypes -spec-dir ./openapi -tag v1.34.0 -out ...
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

type schema = map[string]any

type spec struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

func main() {
	specDir := flag.String("spec-dir", "", "directory with *_openapi.json files (default: download)")
	tag := flag.String("tag", "", "Kubernetes release tag, e.g. v1.34.0 (required)")
	out := flag.String("out", "", "output file (required)")
	docsOut := flag.String("docs-out", "", "also write the field docs bundle to this file")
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
	groups, err := packageGroups(defs)
	if err != nil {
		log.Fatal(err)
	}
	docs := &types.DocBundle{KubeVersion: b.KubeVersion, Types: map[string]*types.Docs{}}
	exported := map[string]string{}
	for _, name := range sortedKeys(defs) {
		if types.IsSpecialDef(name) {
			continue
		}
		s := defs[name]
		if typ, _ := s["type"].(string); typ != "" && typ != "object" {
			continue // scalar alias; inlined at use sites
		}
		td := types.ObjectFromOpenAPI(s, defs)
		td.Name, td.Module = moduleOf(name, groups)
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
		if d := types.DocsFromOpenAPI(s); d != nil {
			docs.Types[name] = d
		}
	}

	write(*out, func(w io.Writer) error { return types.Encode(w, b) })
	fmt.Fprintf(os.Stderr, "wrote %s: %d types, %d resources\n", *out, len(b.Types), len(b.Resources))
	if *docsOut != "" {
		write(*docsOut, func(w io.Writer) error { return types.EncodeDocs(w, docs) })
		fmt.Fprintf(os.Stderr, "wrote %s: docs of %d types\n", *docsOut, len(docs.Types))
	}
}

func write(file string, encode func(io.Writer) error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		log.Fatal(err)
	}
	f, err := os.Create(file)
	if err != nil {
		log.Fatal(err)
	}
	if err := encode(f); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}

// moduleOf returns a definition's exported name and @k8s module path. Module
// paths are API group/version, as in apiVersion and @crd
// (@k8s//networking.k8s.io/v1), with two exceptions: the core group (whose
// apiVersion is a bare "v1") is core/v1, and the apimachinery meta types,
// which belong to no group, are meta/v1.
func moduleOf(def string, groups map[string]string) (name, module string) {
	parts := strings.Split(def, ".")
	name = parts[len(parts)-1]
	if len(parts) < 3 || !versionRe.MatchString(parts[len(parts)-2]) {
		return name, ""
	}
	pkg := strings.Join(parts[:len(parts)-1], ".")
	version := parts[len(parts)-2]
	if strings.HasPrefix(pkg, metaPkg) {
		return name, "meta/" + version
	}
	group, ok := groups[pkg]
	switch {
	case !ok:
		return name, "" // a package with no resources (e.g. apimachinery internals): not exported
	case group == "":
		return name, "core/" + version
	}
	return name, group + "/" + version
}

const metaPkg = "io.k8s.apimachinery.pkg.apis.meta."

// packageGroups maps each definition package ("io.k8s.api.networking.v1")
// to its API group, from the group/version/kind its resource types declare.
func packageGroups(defs map[string]schema) (map[string]string, error) {
	groups := map[string]string{}
	for _, name := range sortedKeys(defs) {
		gvks, ok := defs[name]["x-kubernetes-group-version-kind"].([]any)
		if !ok || len(gvks) != 1 {
			continue
		}
		pkg := name[:strings.LastIndex(name, ".")]
		if strings.HasPrefix(pkg, metaPkg) {
			continue
		}
		g := gvks[0].(map[string]any)
		group, version := g["group"].(string), g["version"].(string)
		if !strings.HasSuffix(pkg, "."+version) {
			return nil, fmt.Errorf("%s: group/version %s/%s doesn't match its package", name, group, version)
		}
		if prev, ok := groups[pkg]; ok && prev != group {
			return nil, fmt.Errorf("package %s has types of groups %q and %q", pkg, prev, group)
		}
		groups[pkg] = group
	}
	return groups, nil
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
