package scan

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func sampleReport() Report {
	return Report{
		GeneratedAt: "2026-10-11T12:00:00Z",
		ChurnMonths: 12,
		Top:         50,
		Repos: []RepoSummary{
			{Name: "alpha", Stack: "go", Files: 10, Findings: 1},
			{Name: "ops", Stack: "unknown", Files: 3, Notes: []string{"no gate.yml: no lint findings"}},
		},
		TotalFindings: 2,
		Clones:        1,
		CrossRepo:     1,
		Findings: []Finding{
			{Repo: "alpha", File: "go/a.go", Line: 12, Tool: "lint", Severity: SeverityError, Message: "error return value not checked | x", Hotspot: 40},
			{Repo: "alpha", File: "go/b.go", Line: 3, Tool: "jscpd", Severity: SeverityWarning, Message: "18 lines (140 tokens) duplicated",
				Related: &Location{Repo: "ops", File: "run.sh", Start: 1, End: 18}, Hotspot: 9},
		},
		Hotspots: []Hotspot{{Repo: "alpha", File: "go/a.go", Commits: 4, Complexity: 10, Score: 40}},
	}
}

func TestRenderMarkdown(t *testing.T) {
	md := renderMarkdown(sampleReport())
	for _, want := range []string{
		"# corpos-gate scan report",
		"Findings: 2. Duplicated blocks: 1 (1 across repos). The tables show the top 50.",
		"| alpha | go | 10 | 1 |",
		"ops: no gate.yml: no lint findings",
		"| error | lint | alpha/go/a.go:12 | error return value not checked \\| x | 40 |",
		"| warning | jscpd | alpha/go/b.go:3 | 18 lines (140 tokens) duplicated, also at ops/run.sh:1-18 | 9 |",
		"| alpha/go/a.go | 4 | 10 | 40 |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
}

func TestWriteReports(t *testing.T) {
	written := map[string][]byte{}
	write := func(p string, data []byte) error { written[p] = data; return nil }
	if err := WriteReports(sampleReport(), "/out", write); err != nil {
		t.Fatalf("WriteReports: %v", err)
	}
	var back Report
	if err := json.Unmarshal(written[filepath.Join("/out", "scan-report.json")], &back); err != nil {
		t.Fatalf("json report: %v", err)
	}
	if back.TotalFindings != 2 || back.Findings[1].Related.File != "run.sh" {
		t.Fatalf("json round trip lost data: %+v", back)
	}
	if !strings.HasPrefix(string(written[filepath.Join("/out", "scan-report.md")]), "# corpos-gate scan report") {
		t.Fatal("markdown report not written")
	}
}

func TestWriteReportsSurfacesWriteErrors(t *testing.T) {
	boom := errors.New("disk full")
	err := WriteReports(sampleReport(), "/out", func(string, []byte) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("want the write error, got %v", err)
	}
}
