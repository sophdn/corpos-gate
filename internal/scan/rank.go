package scan

import (
	"fmt"
	"sort"
)

// hotspots scores every file: commits in the churn window × the file's
// highest function complexity. A file with no measured complexity (no
// functions, or a language the scan does not measure) counts as 1, so churn
// alone ranks it. Files are returned in the given order.
func hotspots(repo string, files []string, churn, complexity map[string]int) []Hotspot {
	out := make([]Hotspot, 0, len(files))
	for _, f := range files {
		cx := complexity[f]
		if cx < 1 {
			cx = 1
		}
		out = append(out, Hotspot{Repo: repo, File: f, Commits: churn[f], Complexity: cx, Score: churn[f] * cx})
	}
	return out
}

// rank builds the report body: the lint and analysis findings plus one
// duplication finding per clone, each carrying its file's hotspot score (the
// hotter copy for a clone), ordered by severity, then hotspot score, then
// location, and cut to top. Totals are counted before the cut.
func rank(findings []Finding, clones []Clone, spots []Hotspot, top int) Report {
	score := make(map[string]int, len(spots))
	for _, h := range spots {
		score[h.Repo+"/"+h.File] = h.Score
	}
	all := make([]Finding, 0, len(findings)+len(clones))
	for _, f := range findings {
		f.Hotspot = score[f.Repo+"/"+f.File]
		all = append(all, f)
	}
	cross := 0
	for _, c := range clones {
		if c.First.Repo != c.Second.Repo {
			cross++
		}
		all = append(all, cloneFinding(c, score))
	}
	sort.SliceStable(all, func(i, j int) bool { return findingLess(all[i], all[j]) })

	ranked := append([]Hotspot(nil), spots...)
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].Repo+"/"+ranked[i].File < ranked[j].Repo+"/"+ranked[j].File
	})

	return Report{
		TotalFindings: len(all),
		Clones:        len(clones),
		CrossRepo:     cross,
		Findings:      cut(all, top),
		Hotspots:      cut(ranked, top),
	}
}

// cloneFinding turns a clone into a warning on its first copy, pointing at
// the second, scored by the hotter of the two files.
func cloneFinding(c Clone, score map[string]int) Finding {
	hot := score[c.First.Repo+"/"+c.First.File]
	if s := score[c.Second.Repo+"/"+c.Second.File]; s > hot {
		hot = s
	}
	second := c.Second
	return Finding{
		Repo:     c.First.Repo,
		File:     c.First.File,
		Line:     c.First.Start,
		Tool:     "jscpd",
		Severity: SeverityWarning,
		Message:  fmt.Sprintf("%d lines (%d tokens) duplicated", c.Lines, c.Tokens),
		Related:  &second,
		Hotspot:  hot,
	}
}

// findingLess orders by severity, then hotspot score (high first), then
// repo, file, and line, so the report is deterministic.
func findingLess(a, b Finding) bool {
	if a.Severity.rank() != b.Severity.rank() {
		return a.Severity.rank() < b.Severity.rank()
	}
	if a.Hotspot != b.Hotspot {
		return a.Hotspot > b.Hotspot
	}
	if a.Repo != b.Repo {
		return a.Repo < b.Repo
	}
	if a.File != b.File {
		return a.File < b.File
	}
	return a.Line < b.Line
}

// cut keeps the first n items; n <= 0 keeps everything.
func cut[T Finding | Hotspot](items []T, n int) []T {
	if n <= 0 || len(items) <= n {
		return items
	}
	return items[:n]
}
