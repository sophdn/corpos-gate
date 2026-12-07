package gate

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// vitestEnvFailure is trimmed vitest output from a run where every test threw
// because a required environment variable was unset, so the check showed only
// "coverage test run failed" above the noise.
const vitestEnvFailure = ` RUN  v3.2.4 /repo

 ❯ |server| src/http/http.test.ts (40 tests | 40 failed) 12ms
 FAIL  |server| src/http/http.test.ts > http > lists items
 FAIL  |server| src/http/http.test.ts > http > creates an item
 FAIL  |server| src/play/gather.test.ts > gather > gathers one record
⎯⎯⎯⎯⎯⎯⎯ Failed Tests 3 ⎯⎯⎯⎯⎯⎯⎯

 FAIL  |server| src/http/http.test.ts > http > lists items
Error: DATABASE_URL is not set — copy .env.example to .env
 ❯ requireDatabaseUrl src/db/test-database.ts:11:11

 Test Files  2 failed (2)
      Tests  3 failed (3)
`

// A failing coverage run leads its output with one line naming the failing
// tests and the first error, then keeps the raw output below it.
func TestTSCoverageTestFailureNamesTestAndError(t *testing.T) {
	cfg := tsCfg(map[string]CheckConfig{"coverage": {
		Enabled: true, Tier: "pre-push", Thresholds: map[string]float64{"lines": 80},
	}})
	f := replying(vitestEnvFailure, 1, nil)
	r := findCheck(t, TSChecks(cfg), "coverage").Run(context.Background(), f.env("/repo"))
	if r.OK {
		t.Fatalf("a failing test run must fail the check: %+v", r)
	}
	summary, rest, _ := strings.Cut(r.Output, "\n")
	for _, want := range []string{
		"a TEST failed",
		"src/http/http.test.ts > http > lists items",
		"Error: DATABASE_URL is not set",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary line missing %q: %q", want, summary)
		}
	}
	if strings.Count(summary, "lists items") != 1 {
		t.Fatalf("a test vitest lists twice must be named once: %q", summary)
	}
	if !strings.HasPrefix(rest, "coverage test run failed:") {
		t.Fatalf("the raw output should follow the summary: %q", rest)
	}
}

func TestTSCoverageFailSummaryCapsAndFallsBack(t *testing.T) {
	var many strings.Builder
	for i := range 9 {
		fmt.Fprintf(&many, " FAIL  src/t%d.test.ts > case %d\n", i, i)
	}
	got := tsCoverageTestFailSummary(many.String())
	if !strings.Contains(got, "+6 more") {
		t.Fatalf("a long failure list should be capped: %q", got)
	}
	if got := tsCoverageTestFailSummary("something else broke"); !strings.HasSuffix(got, "; see output") {
		t.Fatalf("no recognizable marker should fall back to see output: %q", got)
	}
	jest := " FAIL  src/a.test.ts\n  ● suite › case\n\n    TypeError: x is not a function\n"
	got = tsCoverageTestFailSummary(jest)
	if !strings.Contains(got, "src/a.test.ts") || !strings.Contains(got, "TypeError: x is not a function") {
		t.Fatalf("jest output should name the file and the error: %q", got)
	}
	long := "Error: " + strings.Repeat("x", 300)
	if got := tsCoverageTestFailSummary(long); !strings.HasSuffix(got, "…") || len([]rune(got)) > 260 {
		t.Fatalf("a long first error should be cut: %q", got)
	}
}

// A run that passed every test but missed a coverage threshold exits non-zero
// too. Its summary must say the floor was missed, not that a test failed.
func TestTSCoverageFloorMissIsNotCalledATestFailure(t *testing.T) {
	vitest := " Test Files  208 passed (208)\n      Tests  1852 passed (1852)\n" +
		"ERROR: Coverage for branches (94.87%) does not meet global threshold (95%)\n"
	got := tsCoverageTestFailSummary(vitest)
	if strings.Contains(got, "TEST failed") || !strings.Contains(got, "floor not met: branches 94.87% < 95%") {
		t.Fatalf("a floor miss should be named as one: %q", got)
	}
	jest := `Jest: "global" coverage threshold for lines (90%) not met: 88.1%` + "\n"
	if got := tsCoverageTestFailSummary(jest); !strings.Contains(got, "floor not met: lines 88.1% < 90%") {
		t.Fatalf("jest's threshold line should be read too: %q", got)
	}
	both := " FAIL  src/a.test.ts > case\nError: boom\n" + vitest
	got = tsCoverageTestFailSummary(both)
	if !strings.Contains(got, "TEST failed") || strings.Contains(got, "not a coverage-floor breach") ||
		!strings.Contains(got, "floor not met: branches 94.87% < 95%") {
		t.Fatalf("a test failure and a floor miss should both be named: %q", got)
	}
}
