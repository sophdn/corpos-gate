package scan

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestHotspotsScoreChurnTimesComplexity(t *testing.T) {
	files := []string{"a.go", "b.go", "c.sh", "d.go"}
	churn := map[string]int{"a.go": 4, "b.go": 10, "c.sh": 3}
	cx := map[string]int{"a.go": 20, "b.go": 1}
	got := hotspots("alpha", files, churn, cx)
	want := []Hotspot{
		{Repo: "alpha", File: "a.go", Commits: 4, Complexity: 20, Score: 80},
		{Repo: "alpha", File: "b.go", Commits: 10, Complexity: 1, Score: 10},
		// No measured complexity counts as 1, so churn alone ranks the file.
		{Repo: "alpha", File: "c.sh", Commits: 3, Complexity: 1, Score: 3},
		{Repo: "alpha", File: "d.go", Commits: 0, Complexity: 1, Score: 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hotspots = %+v, want %+v", got, want)
	}
}

func TestRankOrdersBySeverityThenHotspotAndCuts(t *testing.T) {
	spots := []Hotspot{
		{Repo: "alpha", File: "hot.go", Score: 90},
		{Repo: "alpha", File: "warm.go", Score: 40},
		{Repo: "beta", File: "cold.go", Score: 1},
	}
	findings := []Finding{
		{Repo: "beta", File: "cold.go", Line: 2, Severity: SeverityError, Tool: "lint"},
		{Repo: "alpha", File: "warm.go", Line: 5, Severity: SeverityWarning, Tool: "jscpd",
			Related: &Location{Repo: "alpha", File: "hot.go"}},
		{Repo: "alpha", File: "warm.go", Line: 9, Severity: SeverityError, Tool: "lint"},
	}
	clones := []Clone{}
	rep := rank(findings, clones, spots, 2)
	var got []string
	for _, f := range rep.Findings {
		got = append(got, f.Repo+"/"+f.File+":"+string(f.Severity))
	}
	if want := []string{"alpha/warm.go:error", "beta/cold.go:error"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranked findings = %v, want %v", got, want)
	}
	if rep.TotalFindings != 3 {
		t.Errorf("TotalFindings = %d, want 3 (counted before the cut)", rep.TotalFindings)
	}
	if rep.Findings[0].Hotspot != 40 {
		t.Errorf("finding hotspot = %d, want its file's score 40", rep.Findings[0].Hotspot)
	}
	if len(rep.Hotspots) != 2 || rep.Hotspots[0].File != "hot.go" {
		t.Errorf("hotspots = %+v, want the top 2 by score", rep.Hotspots)
	}
}

func TestDuplicationFindingTakesTheHotterCopy(t *testing.T) {
	spots := []Hotspot{{Repo: "alpha", File: "a.go", Score: 5}, {Repo: "beta", File: "b.go", Score: 30}}
	clones := []Clone{{
		First:  Location{Repo: "alpha", File: "a.go", Start: 3, End: 20},
		Second: Location{Repo: "beta", File: "b.go", Start: 1, End: 18},
		Lines:  18, Tokens: 140,
	}}
	rep := rank(nil, clones, spots, 10)
	if len(rep.Findings) != 1 {
		t.Fatalf("want one duplication finding, got %+v", rep.Findings)
	}
	f := rep.Findings[0]
	if f.Tool != "jscpd" || f.Severity != SeverityWarning || f.Hotspot != 30 || f.Related == nil || f.Related.Repo != "beta" {
		t.Fatalf("duplication finding = %+v", f)
	}
	if !strings.Contains(f.Message, "18 lines") || rep.Clones != 1 || rep.CrossRepo != 1 {
		t.Fatalf("message %q, clones %d, cross-repo %d", f.Message, rep.Clones, rep.CrossRepo)
	}
}

// TestFindingOrderBreaksTiesByLocation keeps equal-severity, equal-hotspot
// findings in repo, file, line order, so two runs produce the same report.
func TestFindingOrderBreaksTiesByLocation(t *testing.T) {
	in := []Finding{
		{Repo: "beta", File: "a.go", Line: 1, Severity: SeverityWarning},
		{Repo: "alpha", File: "b.go", Line: 9, Severity: SeverityWarning},
		{Repo: "alpha", File: "b.go", Line: 2, Severity: SeverityWarning},
		{Repo: "alpha", File: "a.go", Line: 5, Severity: SeverityWarning},
	}
	rep := rank(in, nil, nil, 0)
	var got []string
	for _, f := range rep.Findings {
		got = append(got, fmt.Sprintf("%s/%s:%d", f.Repo, f.File, f.Line))
	}
	if want := []string{"alpha/a.go:5", "alpha/b.go:2", "alpha/b.go:9", "beta/a.go:1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestComplexityScoreWithoutANumber(t *testing.T) {
	if got := complexityScore("some other message"); got != 0 {
		t.Fatalf("complexityScore = %d, want 0", got)
	}
}
