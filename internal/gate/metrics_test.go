package gate

import (
	"regexp"
	"testing"
)

func TestExtractMetrics(t *testing.T) {
	cases := []struct {
		name             string
		results          []Result
		wantCov, wantMut float64
	}{
		{"none", []Result{{Name: "build", Output: "ok"}}, -1, -1},
		{"empty", nil, -1, -1},
		{"parsed", []Result{
			{Name: "coverage", Skipped: true, Output: "coverage 99.9%"}, // skipped: ignored
			{Name: "coverage", Output: "coverage 80.0% >= floor"},
			{Name: "mutation", Output: "The mutation score is 0.750000 (3 passed)"},
			{Name: "unrelated", Output: "coverage 12.0% mutation score is 0.1"},
		}, 80.0, 0.75},
		{"failing coverage still reports", []Result{{Name: "coverage", Output: "coverage 91.5% < 95% floor"}}, 91.5, -1},
		{"unparseable", []Result{{Name: "coverage", Output: "coverage test run failed"}, {Name: "mutation", Output: "no score"}}, -1, -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cov, mut := ExtractMetrics(c.results)
			if cov != c.wantCov || mut != c.wantMut {
				t.Fatalf("ExtractMetrics = (%v, %v), want (%v, %v)", cov, mut, c.wantCov, c.wantMut)
			}
		})
	}
}

func TestParseFirstFloat(t *testing.T) {
	if v, ok := parseFirstFloat(coverageRE, "coverage 77.25% ok"); !ok || v != 77.25 {
		t.Fatalf("got %v %v", v, ok)
	}
	if _, ok := parseFirstFloat(coverageRE, "nothing"); ok {
		t.Fatal("no match must report false")
	}
	// A capture that does not parse as a float reports false.
	if _, ok := parseFirstFloat(regexp.MustCompile(`cov (\w+)%`), "cov high%"); ok {
		t.Fatal("unparseable capture must report false")
	}
}
