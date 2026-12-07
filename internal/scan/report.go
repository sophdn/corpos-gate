package scan

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// Report file names inside the output directory.
const (
	jsonReportName     = "scan-report.json"
	markdownReportName = "scan-report.md"
)

// WriteReports writes the report as JSON and as Markdown into outDir.
func WriteReports(r Report, outDir string, write func(path string, data []byte) error) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("encode scan report: %w", err)
	}
	if err := write(filepath.Join(outDir, jsonReportName), append(data, '\n')); err != nil {
		return fmt.Errorf("write json report: %w", err)
	}
	if err := write(filepath.Join(outDir, markdownReportName), []byte(renderMarkdown(r))); err != nil {
		return fmt.Errorf("write markdown report: %w", err)
	}
	return nil
}

// renderMarkdown renders the report for a human reader: what was scanned,
// what the scan could not see, then the ranked findings and hotspots.
func renderMarkdown(r Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# corpos-gate scan report\n\nGenerated %s. Hotspot score = commits in the last %d months × the file's highest function complexity.\n\n",
		r.GeneratedAt, r.ChurnMonths)
	fmt.Fprintf(&b, "Findings: %d. Duplicated blocks: %d (%d across repos). The tables show the top %d.\n\n",
		r.TotalFindings, r.Clones, r.CrossRepo, r.Top)

	b.WriteString("## Repositories\n\n| repo | stack | files | findings |\n|---|---|---|---|\n")
	var notes []string
	for _, s := range r.Repos {
		fmt.Fprintf(&b, "| %s | %s | %d | %d |\n", s.Name, s.Stack, s.Files, s.Findings)
		for _, n := range s.Notes {
			notes = append(notes, fmt.Sprintf("- %s: %s", s.Name, n))
		}
	}
	if len(notes) > 0 {
		b.WriteString("\nNot scanned in full:\n\n" + strings.Join(notes, "\n") + "\n")
	}

	b.WriteString("\n## Findings\n\n| severity | tool | location | message | hotspot |\n|---|---|---|---|---|\n")
	for _, f := range r.Findings {
		msg := f.Message
		if f.Related != nil {
			msg += fmt.Sprintf(", also at %s/%s:%d-%d", f.Related.Repo, f.Related.File, f.Related.Start, f.Related.End)
		}
		fmt.Fprintf(&b, "| %s | %s | %s/%s:%d | %s | %d |\n", f.Severity, f.Tool, f.Repo, f.File, f.Line, cell(msg), f.Hotspot)
	}

	b.WriteString("\n## Hotspots\n\n| file | commits | complexity | score |\n|---|---|---|---|\n")
	for _, h := range r.Hotspots {
		fmt.Fprintf(&b, "| %s/%s | %d | %d | %d |\n", h.Repo, h.File, h.Commits, h.Complexity, h.Score)
	}
	return b.String()
}

// cell makes text safe inside a Markdown table cell.
func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}
