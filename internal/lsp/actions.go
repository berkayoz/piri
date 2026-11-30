package lsp

import (
	"regexp"
	"sort"
	"strings"

	"piri.dev/piri/pkg/eval"
)

// Code actions:
//   - quick fixes: add a load() for an undefined name, apply a "did you
//     mean" suggestion, format a file piri lint says isn't formatted;
//   - source.organizeImports: merge, prune and sort load() statements.

const (
	kindQuickFix        = "quickfix"
	kindOrganizeImports = "source.organizeImports"
)

var (
	undefinedRe  = regexp.MustCompile(`^undefined: ([A-Za-z_][A-Za-z0-9_]*)`)
	didYouMeanRe = regexp.MustCompile(`\(did you mean "?([^"?]+)"?\?\)`)
)

func (s *Server) codeActions(d *document, p codeActionParams) []codeAction {
	out := []codeAction{}
	want := func(kind string) bool {
		if len(p.Context.Only) == 0 {
			return true
		}
		for _, k := range p.Context.Only {
			if k == kind || strings.HasPrefix(kind, k+".") {
				return true
			}
		}
		return false
	}
	edit := func(edits []textEdit) *workspaceEdit {
		return &workspaceEdit{Changes: map[string][]textEdit{d.uri: edits}}
	}
	if want(kindQuickFix) {
		for _, diag := range p.Context.Diagnostics {
			// "did you mean": replace the word the diagnostic covers.
			if m := didYouMeanRe.FindStringSubmatch(diag.Message); m != nil && diag.Range.Start.Line == diag.Range.End.Line && diag.Range.Start != diag.Range.End {
				out = append(out, codeAction{
					Title: "Change to " + m[1], Kind: kindQuickFix, IsPreferred: true,
					Diagnostics: []diagnostic{diag},
					Edit:        edit([]textEdit{{Range: diag.Range, NewText: m[1]}}),
				})
			}
			if m := undefinedRe.FindStringSubmatch(diag.Message); m != nil && kindOf(d.path) == fileStar {
				out = append(out, s.loadFixes(d, m[1], diag)...)
			}
			if strings.Contains(diag.Message, "is not formatted (run piri fmt)") {
				if es := s.format(d); len(es) > 0 {
					out = append(out, codeAction{Title: "Format file", Kind: kindQuickFix, IsPreferred: true, Diagnostics: []diagnostic{diag}, Edit: edit(es)})
				}
			}
		}
	}
	if want(kindOrganizeImports) && kindOf(d.path) == fileStar {
		if f, err := eval.FileOptions.Parse(d.name(), d.t.src, 0); err == nil {
			if es := organizeLoads(d, f); len(es) > 0 {
				out = append(out, codeAction{Title: "Organize loads", Kind: kindOrganizeImports, Edit: edit(es)})
			}
		}
	}
	return out
}

// loadFixes offers a load() for every module that exports name.
func (s *Server) loadFixes(d *document, name string, diag diagnostic) []codeAction {
	a := s.newAnalysis(s.modelFor(d.path))
	off := d.t.offset(diag.Range.Start)
	p := parseAt(d.name(), d.t.src, off, false)
	f := a.newFile(d.path, p.src)
	f.ast = p.ast
	var cands []importCand
	for _, c := range a.importCandidates(f) {
		if c.name == name {
			cands = append(cands, c)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].rank != cands[j].rank {
			return cands[i].rank < cands[j].rank
		}
		return cands[i].label < cands[j].label
	})
	var out []codeAction
	for _, c := range cands {
		es := loadEdits(d, p.ast, c.label, name)
		if len(es) == 0 {
			continue
		}
		out = append(out, codeAction{
			Title: loadTitle(c.label, name), Kind: kindQuickFix, IsPreferred: len(cands) == 1,
			Diagnostics: []diagnostic{diag},
			Edit:        &workspaceEdit{Changes: map[string][]textEdit{d.uri: es}},
		})
	}
	return out
}
