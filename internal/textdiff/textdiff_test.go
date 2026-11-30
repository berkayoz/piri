package textdiff

import gotesting "testing"

func TestUnifiedDiff(t *gotesting.T) {
	a := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\n"
	b := "a\nb\nc\nX\ne\nf\ng\nh\ni\nj\nk\nl\nm\n"
	want := "--- old\n+++ new\n@@ -1,7 +1,7 @@\n a\n b\n c\n-d\n+X\n e\n f\n g\n@@ -10,3 +10,4 @@\n j\n k\n l\n+m\n"
	if got := Unified("old", "new", a, b); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if Unified("a", "b", "x\n", "x\n") != "" {
		t.Error("equal texts should give no diff")
	}
	if got := Unified("a", "b", "", "x\n"); got != "--- a\n+++ b\n@@ -1,0 +1,1 @@\n+x\n" {
		t.Errorf("from empty: %q", got)
	}
}

func TestEdits(t *gotesting.T) {
	apply := func(a string, es []Edit) string {
		lines := splitKeep(a)
		var out string
		i := 0
		for _, e := range es {
			for ; i < e.Start; i++ {
				out += lines[i]
			}
			out += e.Text
			i = e.End
		}
		for ; i < len(lines); i++ {
			out += lines[i]
		}
		return out
	}
	for _, c := range [][2]string{
		{"a\nb\nc\n", "a\nB\nc\n"},
		{"a\nb\nc\n", "a\nc\n"},
		{"a\nc\n", "a\nb\nc\n"},
		{"a\nb", "a\nb\n"},
		{"", "x\n"},
		{"x\n", ""},
		{"1\n2\n3\n4\n5\n", "0\n1\n3\n4\n6\n"},
	} {
		if got := apply(c[0], Edits(c[0], c[1])); got != c[1] {
			t.Errorf("Edits(%q, %q) applied = %q", c[0], c[1], got)
		}
	}
	if es := Edits("same\n", "same\n"); len(es) != 0 {
		t.Errorf("equal texts: %+v", es)
	}
}
