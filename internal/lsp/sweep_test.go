package lsp

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestSweep runs completion, hover, definition, highlights, prepare
// rename and call hierarchy at many positions of every example file and
// fails on a panic.
func TestSweep(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	s := newServer(strings.NewReader(""), discard{}, nil)
	s.lintOff = true
	s.initialize(initializeParams{})
	root := filepath.Join(repoRoot(t), "examples")
	n := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || kindOf(p) == fileOther || strings.Contains(p, "/crds/") || strings.Contains(p, "/snapshots/") {
			return nil
		}
		src, _ := s.readFile(p)
		doc := &document{uri: pathToURI(p), path: p, t: newText(src, false)}
		s.docs[p] = doc
		step := max(len(src)/150, 1)
		for off := 0; off <= len(src); off += step {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s offset %d (%q): panic: %v", p, off, src[max(off-20, 0):off], r)
					}
				}()
				pos := doc.t.position(off)
				s.highlights(doc, pos)
				_, _ = s.prepareRename(doc, pos)
				for _, item := range s.prepareCallHierarchy(doc, pos) {
					s.outgoingCalls(item)
				}
				switch kindOf(p) {
				case fileStar:
					s.completeStar(doc, off)
					s.hoverStar(doc, off)
					s.definitionStar(doc, off)
				case fileYAML:
					s.completeValues(doc, off)
					s.hoverValues(doc, off)
					s.definitionValues(doc, off)
				}
				n++
			}()
		}
		return nil
	})
	t.Logf("%d positions", n)
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
