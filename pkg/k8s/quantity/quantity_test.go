package quantity

import "testing"

func TestParseAndCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"100m": "100m", "0.1": "100m", "1.5": "1500m", "2000m": "2", "1Gi": "1Gi", "1024Mi": "1Gi",
		"1536Mi": "1536Mi", "1.5Gi": "1536Mi", "1e3": "1e3", "1E-3": "1e-3", "1k": "1k", "1000": "1k",
		"+5": "5", "-1.5": "-1500m", ".5": "500m", "5.": "5", "0": "0", "1n": "1n", "0.1n": "1n",
		"12Ki": "12Ki", "1000Ki": "1000Ki", "512": "512", "0.5Ki": "512", "1M": "1M", "1E": "1E",
	} {
		q, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		if got := q.String(); got != want {
			t.Errorf("Parse(%q).String() = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"", "lots", "1.2.3", "1 Gi", "1gi", "Mi", "1e", "1e1.5", "--1", "1KiB", "1K", "e3", "."} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) should fail", in)
		}
	}
	q, _ := Parse("250m")
	if q.MilliValue().Int64() != 250 || q.IntValue().Int64() != 1 {
		t.Errorf("250m: milli=%v value=%v", q.MilliValue(), q.IntValue())
	}
}
