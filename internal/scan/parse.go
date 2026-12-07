package scan

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// parseChurn counts how many commits touched each file, from the output of
// `git log --name-only --format=` (one path per line, blank lines between
// commits).
func parseChurn(out string) map[string]int {
	counts := map[string]int{}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			counts[line]++
		}
	}
	return counts
}

// gocognitEntry is one function in `gocognit -json` output.
type gocognitEntry struct {
	Complexity int `json:"Complexity"`
	Pos        struct {
		Filename string `json:"Filename"`
	} `json:"Pos"`
}

// parseGocognit returns each file's highest function complexity from
// `gocognit -json` run in unitDir. Paths come back repo-relative.
func parseGocognit(out []byte, unitDir string) (map[string]int, error) {
	var entries []gocognitEntry
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, fmt.Errorf("parse gocognit output: %w", err)
	}
	maxes := map[string]int{}
	for _, e := range entries {
		file := path.Join(unitDir, filepath.ToSlash(e.Pos.Filename))
		if e.Complexity > maxes[file] {
			maxes[file] = e.Complexity
		}
	}
	return maxes, nil
}

// complexityRule is the sonarjs rule the scan runs at threshold 0, so it
// reports every function's cognitive complexity.
const complexityRule = "sonarjs/cognitive-complexity"

// complexityMessage pulls the score out of the rule's message.
var complexityMessage = regexp.MustCompile(`Cognitive Complexity from (\d+) to`)

type eslintFile struct {
	FilePath string `json:"filePath"`
	Messages []struct {
		RuleID   string `json:"ruleId"`
		Severity int    `json:"severity"`
		Line     int    `json:"line"`
		Message  string `json:"message"`
	} `json:"messages"`
}

// parseESLint reads `eslint -f json` output run with the complexity rule at
// threshold 0. It returns each file's highest function complexity and the
// error-level findings: every error from another rule, and a complexity
// result only when it exceeds limit (the repo's real threshold). Warnings are
// advisory and left out.
func parseESLint(out []byte, repoPath string, limit int) (map[string]int, []Finding, error) {
	var files []eslintFile
	if err := json.Unmarshal(out, &files); err != nil {
		return nil, nil, fmt.Errorf("parse eslint output: %w", err)
	}
	maxes := map[string]int{}
	var findings []Finding
	for _, f := range files {
		rel := relToRepo(f.FilePath, repoPath)
		for _, m := range f.Messages {
			if m.RuleID == complexityRule {
				score := complexityScore(m.Message)
				if score > maxes[rel] {
					maxes[rel] = score
				}
				if score > limit {
					findings = append(findings, Finding{File: rel, Line: m.Line, Tool: "eslint", Rule: m.RuleID,
						Severity: SeverityError, Message: fmt.Sprintf("Cognitive Complexity %d is over the limit of %d", score, limit)})
				}
				continue
			}
			if m.Severity == 2 {
				findings = append(findings, Finding{File: rel, Line: m.Line, Tool: "eslint", Rule: m.RuleID,
					Severity: SeverityError, Message: m.Message})
			}
		}
	}
	return maxes, findings, nil
}

// complexityScore is the number in a cognitive-complexity message, or 0.
func complexityScore(msg string) int {
	m := complexityMessage.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// locationLine matches a "file:line[:col]: message" tool line.
var locationLine = regexp.MustCompile(`^(\S+\.[A-Za-z0-9]+):(\d+)(?::\d+)?:\s*(.+)$`)

// parseLocations turns a failing check's output into findings, one per
// "file:line[:col]: message" line; other lines (summaries, go notices) are
// skipped. A relative path is resolved against each unit dir and kept only
// when it names a tracked file; an absolute path is made repo-relative.
func parseLocations(out, tool, repoPath string, unitDirs []string, tracked map[string]bool) []Finding {
	var findings []Finding
	for _, line := range strings.Split(out, "\n") {
		m := locationLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		file, ok := resolveFile(m[1], repoPath, unitDirs, tracked)
		if !ok {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		findings = append(findings, Finding{File: file, Line: n, Tool: tool, Severity: SeverityError, Message: m[3]})
	}
	return findings
}

// resolveFile maps a tool's path to a tracked repo-relative file.
func resolveFile(p, repoPath string, unitDirs []string, tracked map[string]bool) (string, bool) {
	if filepath.IsAbs(p) {
		rel := relToRepo(p, repoPath)
		return rel, tracked[rel]
	}
	p = strings.TrimPrefix(filepath.ToSlash(p), "./")
	if tracked[p] {
		return p, true
	}
	for _, dir := range unitDirs {
		if joined := path.Join(dir, p); tracked[joined] {
			return joined, true
		}
	}
	return "", false
}

// relToRepo makes an absolute path relative to repoPath, slash-separated.
func relToRepo(p, repoPath string) string {
	rel, err := filepath.Rel(repoPath, p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

type jscpdLocation struct {
	Name  string `json:"name"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type jscpdReport struct {
	Duplicates []struct {
		Format     string        `json:"format"`
		Lines      int           `json:"lines"`
		Tokens     int           `json:"tokens"`
		FirstFile  jscpdLocation `json:"firstFile"`
		SecondFile jscpdLocation `json:"secondFile"`
	} `json:"duplicates"`
}

// parseJscpd reads jscpd's JSON report (run with --absolute) and maps each
// clone's files to their repositories. A clone touching a file outside every
// listed repo is dropped.
func parseJscpd(out []byte, repos []Repo) ([]Clone, error) {
	var rep jscpdReport
	if err := json.Unmarshal(out, &rep); err != nil {
		return nil, fmt.Errorf("parse jscpd report: %w", err)
	}
	var clones []Clone
	for _, d := range rep.Duplicates {
		first, ok1 := locate(d.FirstFile, repos)
		second, ok2 := locate(d.SecondFile, repos)
		if !ok1 || !ok2 {
			continue
		}
		clones = append(clones, Clone{First: first, Second: second, Lines: d.Lines, Tokens: d.Tokens, Format: d.Format})
	}
	return clones, nil
}

// locate finds the repository holding an absolute jscpd path.
func locate(l jscpdLocation, repos []Repo) (Location, bool) {
	for _, r := range repos {
		prefix := strings.TrimSuffix(r.Path, "/") + "/"
		if strings.HasPrefix(l.Name, prefix) {
			return Location{Repo: r.Name, File: strings.TrimPrefix(l.Name, prefix), Start: l.Start, End: l.End}, true
		}
	}
	return Location{}, false
}
