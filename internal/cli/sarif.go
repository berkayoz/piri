package cli

// SARIF output of piri lint (lint -o sarif): SARIF 2.1.0, the standard
// format of static analysis results, which editors' linter integrations
// and code-scanning services read.

import (
	"encoding/json"
	"io"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/diag"
)

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool               sarifTool                   `json:"tool"`
	OriginalURIBaseIDs map[string]sarifArtifactLoc `json:"originalUriBaseIds,omitempty"`
	ColumnKind         string                      `json:"columnKind"`
	Results            []sarifResult               `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	Version        string      `json:"version"`
	InformationURI string      `json:"informationUri,omitempty"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID               string       `json:"id"`
	ShortDescription sarifMessage `json:"shortDescription"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations,omitempty"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	ArtifactLocation sarifArtifactLoc `json:"artifactLocation"`
	Region           *sarifRegion     `json:"region,omitempty"`
}

type sarifArtifactLoc struct {
	URI       string `json:"uri"`
	URIBaseID string `json:"uriBaseId,omitempty"`
}

type sarifRegion struct {
	StartLine   int `json:"startLine"`
	StartColumn int `json:"startColumn,omitempty"`
	EndColumn   int `json:"endColumn,omitempty"`
}

// stageRules describe the stages of diagnostics, which are the rules of
// the SARIF results.
var stageRules = map[string]string{
	"package":   "The package's manifest and files.",
	"profile":   "The Kubernetes profile.",
	"schema":    "The values schema.",
	"values":    "Values validated against the schema.",
	"types":     "Static type errors in Starlark files.",
	"eval":      "Errors evaluating Starlark files.",
	"normalize": "Normalization of the rendered objects.",
	"lint":      "Package checks of piri lint.",
	"policy":    "Policy rules.",
}

// srcRoot is the base of the URIs of the package's files.
const srcRoot = "PKGROOT"

var originLine = regexp.MustCompile(`^(.*):(\d+)$`)

// writeSARIF writes the findings of lint on the package in dir.
func writeSARIF(w io.Writer, dir string, r *lintReport) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	run := sarifRun{
		Tool: sarifTool{Driver: sarifDriver{
			Name:           "piri",
			Version:        version.Version,
			InformationURI: "https://piri.dev",
		}},
		OriginalURIBaseIDs: map[string]sarifArtifactLoc{
			srcRoot: {URI: fileURI(abs) + "/"},
		},
		// diag columns count runes.
		ColumnKind: "unicodeCodePoints",
		Results:    []sarifResult{},
	}
	used := map[string]bool{}
	for _, d := range append(slices.Clone(r.errors), r.warnings...) {
		res, rule := sarifResultOf(d, r.files[d])
		used[rule] = true
		run.Results = append(run.Results, res)
	}
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for k := range used {
			if !yield(k) {
				return
			}
		}
	}) {
		desc := stageRules[id]
		if desc == "" {
			desc = "Diagnostics of the " + id + " stage."
		}
		run.Tool.Driver.Rules = append(run.Tool.Driver.Rules, sarifRule{ID: id, ShortDescription: sarifMessage{desc}})
	}
	if run.Tool.Driver.Rules == nil {
		run.Tool.Driver.Rules = []sarifRule{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs:    []sarifRun{run},
	})
}

// sarifResultOf converts a finding. file names the package file a
// finding without a location is about, if any. A finding in a
// dependency or in @std is placed at the innermost call in the package,
// if any; its own location is then part of the message.
func sarifResultOf(d *diag.Diagnostic, file string) (sarifResult, string) {
	level := "error"
	if d.Severity == diag.Warning {
		level = "warning"
	}
	rule := d.Stage
	if rule == "" {
		rule = "lint"
	}
	loc := d.Location
	if !inPackage(loc) {
		loc = diag.Location{}
		for _, fr := range d.Stack {
			if inPackage(fr.Location) {
				loc = fr.Location
				break
			}
		}
	}
	var phys *sarifPhysical
	switch {
	case !loc.IsZero():
		phys = &sarifPhysical{ArtifactLocation: sarifArtifactLoc{URI: loc.File, URIBaseID: srcRoot}}
		if loc.Line > 0 {
			phys.Region = &sarifRegion{StartLine: loc.Line, StartColumn: loc.Col}
			if loc.Col > 0 && loc.Span > 0 {
				phys.Region.EndColumn = loc.Col + loc.Span
			}
		}
	case d.Origin != "" && originLine.MatchString(d.Origin):
		m := originLine.FindStringSubmatch(d.Origin)
		line, _ := strconv.Atoi(m[2])
		phys = &sarifPhysical{ArtifactLocation: artifactOf(m[1]), Region: &sarifRegion{StartLine: line}}
	case file != "":
		phys = &sarifPhysical{ArtifactLocation: sarifArtifactLoc{URI: file, URIBaseID: srcRoot}}
	}
	msg := d.Message
	if d.Origin != "" && !originLine.MatchString(d.Origin) {
		msg += " (from " + d.Origin + ")"
	}
	if d.Location != loc && !d.Location.IsZero() {
		msg += "\nat " + d.Location.String()
	}
	if d.Hint != "" {
		msg += "\nhint: " + d.Hint
	}
	for _, n := range d.Notes {
		msg += "\nnote: " + n
	}
	res := sarifResult{RuleID: rule, Level: level, Message: sarifMessage{msg}}
	if phys != nil {
		res.Locations = []sarifLocation{{PhysicalLocation: *phys}}
	}
	return res, rule
}

// inPackage reports whether loc is a location in a file of the package
// being linted.
func inPackage(loc diag.Location) bool {
	return !loc.IsZero() && loc.Package == "" && !strings.HasPrefix(loc.File, "@") && loc.File != "<builtin>"
}

// artifactOf locates a file named by an origin: relative to the package,
// or absolute.
func artifactOf(name string) sarifArtifactLoc {
	if filepath.IsAbs(name) {
		return sarifArtifactLoc{URI: fileURI(name)}
	}
	return sarifArtifactLoc{URI: filepath.ToSlash(name), URIBaseID: srcRoot}
}

// fileURI returns the file URI of an absolute path.
func fileURI(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // a Windows drive
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
