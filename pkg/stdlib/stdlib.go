// Package stdlib embeds the Starlark sources of piri's @std modules.
// Native modules (@std//schema, @std//lifecycle) are provided by pkg/eval.
package stdlib

import (
	"embed"
	"sort"
	"strings"
)

//go:embed *.star
var files embed.FS

// Source returns the source of @std//<name>.
func Source(name string) ([]byte, bool) {
	if strings.ContainsAny(name, "/.") {
		return nil, false
	}
	b, err := files.ReadFile(name + ".star")
	if err != nil {
		return nil, false
	}
	return b, true
}

// Names lists the Starlark @std modules.
func Names() []string {
	ents, _ := files.ReadDir(".")
	var out []string
	for _, e := range ents {
		out = append(out, strings.TrimSuffix(e.Name(), ".star"))
	}
	sort.Strings(out)
	return out
}
