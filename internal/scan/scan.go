package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// Defaults for the report size and the churn window.
const (
	DefaultTop         = 50
	DefaultChurnMonths = 12
)

// tsComplexityLimit is sonarjs's own cognitive-complexity threshold; a
// TypeScript function over it is reported as a finding.
const tsComplexityLimit = 15

const gocognitPackage = "github.com/uudashr/gocognit/cmd/gocognit@"

// sourceExts are the file types the scan reads for duplication and hotspots.
var sourceExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".mjs": true, ".cjs": true, ".sh": true, ".css": true,
}

// skippedDirs hold code that is not the repo's own source.
var skippedDirs = []string{"testdata/", "vendor/", "node_modules/", "dist/"}

// Options selects what to scan and how.
type Options struct {
	Repos []Repo
	// WorkDir receives jscpd's raw report.
	WorkDir string
	Top     int
	// ChurnMonths is the hotspot commit window.
	ChurnMonths     int
	JscpdVersion    string
	GocognitVersion string
	// Ignore holds "<repo name>/<glob>" patterns ("**" crosses directories)
	// left out of duplication and hotspots.
	Ignore []string
}

// Deps carries every side effect, so the pipeline runs against fakes.
type Deps struct {
	Run        gate.Runner
	ReadFile   func(string) ([]byte, error)
	LoadConfig func(path string) (*gate.Config, error)
	Now        func() time.Time
}

// repoScan is what one repository contributed.
type repoScan struct {
	summary  RepoSummary
	files    []string // tracked source files, repo-relative
	findings []Finding
	spots    []Hotspot
}

// Run scans every repo in opts and returns the ranked report.
func Run(ctx context.Context, deps Deps, opts Options) (Report, error) {
	if len(opts.Repos) == 0 {
		return Report{}, errors.New("scan: no repositories to scan")
	}
	if opts.JscpdVersion == "" {
		return Report{}, errors.New("scan: scan.jscpd_version is not set in gate.yml (jscpd must be pinned)")
	}
	ignore := compileIgnore(opts.Ignore)
	since := deps.Now().AddDate(0, -opts.ChurnMonths, 0).Format("2006-01-02")

	var scans []repoScan
	var findings []Finding
	var spots []Hotspot
	var absFiles []string
	for _, repo := range opts.Repos {
		rs, err := scanRepo(ctx, deps, opts, repo, since, ignore)
		if err != nil {
			return Report{}, err
		}
		scans = append(scans, rs)
		findings = append(findings, rs.findings...)
		spots = append(spots, rs.spots...)
		for _, f := range rs.files {
			absFiles = append(absFiles, filepath.Join(repo.Path, f))
		}
	}

	clones, err := runJscpd(ctx, deps, opts, absFiles)
	if err != nil {
		return Report{}, err
	}

	rep := rank(findings, clones, spots, opts.Top)
	rep.GeneratedAt = deps.Now().UTC().Format(time.RFC3339)
	rep.ChurnMonths = opts.ChurnMonths
	rep.Top = opts.Top
	for _, rs := range scans {
		rep.Repos = append(rep.Repos, rs.summary)
	}
	return rep, nil
}

// scanRepo lists, measures, and collects findings for one repository.
func scanRepo(ctx context.Context, deps Deps, opts Options, repo Repo, since string, ignore []*regexp.Regexp) (repoScan, error) {
	files, err := trackedSource(ctx, deps, repo, ignore)
	if err != nil {
		return repoScan{}, err
	}
	tracked := make(map[string]bool, len(files))
	for _, f := range files {
		tracked[f] = true
	}
	logOut, code, err := deps.Run(ctx, repo.Path, "git", "log", "--since="+since, "--name-only", "--format=")
	if err != nil || code != 0 {
		return repoScan{}, commandError("scan "+repo.Name+": git log failed", logOut, code, err)
	}
	churn := parseChurn(logOut)

	rs := repoScan{summary: RepoSummary{Name: repo.Name, Stack: "unknown", Files: len(files)}, files: files}
	cfg, err := deps.LoadConfig(filepath.Join(repo.Path, "gate.yml"))
	var complexity map[string]int
	switch {
	case errors.Is(err, fs.ErrNotExist):
		rs.summary.Notes = append(rs.summary.Notes, "no gate.yml: no lint findings or complexity; churn and duplication only")
	case err != nil:
		rs.summary.Notes = append(rs.summary.Notes, fmt.Sprintf("gate.yml did not load (%v): churn and duplication only", err))
	default:
		rs.summary.Stack = cfg.Stack
		complexity, rs.findings = measure(ctx, deps, opts, repo, cfg, tracked, &rs.summary)
	}
	for i := range rs.findings {
		rs.findings[i].Repo = repo.Name
	}
	rs.summary.Findings = len(rs.findings)
	rs.spots = hotspots(repo.Name, files, churn, complexity)
	return rs, nil
}

// measure collects complexity and findings by the repo's stack. A source
// that fails to run becomes a note, not a silent gap.
func measure(ctx context.Context, deps Deps, opts Options, repo Repo, cfg *gate.Config, tracked map[string]bool, sum *RepoSummary) (map[string]int, []Finding) {
	unitDirs := make([]string, 0, len(cfg.Units))
	for _, u := range cfg.Units {
		unitDirs = append(unitDirs, path.Clean(filepath.ToSlash(u.Dir)))
	}
	complexity := map[string]int{}
	var findings []Finding
	switch cfg.Stack {
	case "go":
		for _, dir := range unitDirs {
			cx, err := goComplexity(ctx, deps, opts, repo, dir)
			if err != nil {
				sum.Notes = append(sum.Notes, err.Error())
				continue
			}
			mergeMax(complexity, cx)
		}
		findings = checkFindings(ctx, deps, repo, cfg, []string{"lint", "deadcode", "nilaway"}, unitDirs, tracked, sum)
	case "ts":
		for _, dir := range unitDirs {
			cx, tsFindings, err := tsComplexity(ctx, deps, repo, dir)
			if err != nil {
				sum.Notes = append(sum.Notes, err.Error())
				continue
			}
			mergeMax(complexity, cx)
			findings = append(findings, tsFindings...)
		}
	default:
		findings = checkFindings(ctx, deps, repo, cfg, []string{"shell"}, unitDirs, tracked, sum)
	}
	return complexity, findings
}

// goComplexity runs the pinned gocognit over one Go unit.
func goComplexity(ctx context.Context, deps Deps, opts Options, repo Repo, unitDir string) (map[string]int, error) {
	if opts.GocognitVersion == "" {
		return nil, errors.New("gocognit skipped: scan.gocognit_version is not set in gate.yml")
	}
	out, code, err := deps.Run(ctx, filepath.Join(repo.Path, unitDir), "go", "run", gocognitPackage+opts.GocognitVersion, "-json", "-test", ".")
	if err != nil || code != 0 {
		return nil, commandError("gocognit failed in "+unitDir, out, code, err)
	}
	return parseGocognit([]byte(jsonPart(out)), unitDir)
}

// tsComplexity runs the repo's own ESLint with sonarjs's complexity rule at
// threshold 0, which reports every function's score. ESLint exits 1 when it
// reports errors, which this run always does.
func tsComplexity(ctx context.Context, deps Deps, repo Repo, unitDir string) (map[string]int, []Finding, error) {
	dir := filepath.Join(repo.Path, unitDir)
	out, code, err := deps.Run(ctx, dir, "npx", "--no-install", "eslint", ".", "-f", "json",
		"--rule", `{"`+complexityRule+`":["error",0]}`)
	if err != nil || code > 1 {
		return nil, nil, commandError("eslint failed in "+unitDir, out, code, err)
	}
	cx, findings, err := parseESLint([]byte(jsonPart(out)), repo.Path, tsComplexityLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("eslint in %s: %w", unitDir, err)
	}
	return cx, findings, nil
}

// checkFindings runs the repo's own gate checks with these names and turns
// every failure into findings. A failure whose output names no file still
// becomes one finding, so it cannot vanish from the report.
func checkFindings(ctx context.Context, deps Deps, repo Repo, cfg *gate.Config, names, unitDirs []string, tracked map[string]bool, sum *RepoSummary) []Finding {
	env := gate.RunEnv{RepoRoot: repo.Path, Run: deps.Run, Out: io.Discard}
	var findings []Finding
	for _, c := range gate.ChecksNamed(cfg, names) {
		r := c.Run(ctx, env)
		switch {
		case r.Err != nil:
			sum.Notes = append(sum.Notes, fmt.Sprintf("check %s could not run: %v", c.Name(), r.Err))
		case r.Skipped:
			sum.Notes = append(sum.Notes, fmt.Sprintf("check %s skipped: %s", c.Name(), firstLine(r.Output)))
		case !r.OK:
			found := parseLocations(r.Output, c.Name(), repo.Path, unitDirs, tracked)
			if len(found) == 0 {
				found = []Finding{{File: "gate.yml", Tool: c.Name(), Severity: SeverityError, Message: firstLine(r.Output)}}
			}
			findings = append(findings, found...)
		}
	}
	return findings
}

// trackedSource lists the repo's tracked source files, minus vendored and
// fixture dirs and anything the ignore patterns match.
func trackedSource(ctx context.Context, deps Deps, repo Repo, ignore []*regexp.Regexp) ([]string, error) {
	out, code, err := deps.Run(ctx, repo.Path, "git", "ls-files")
	if err != nil || code != 0 {
		return nil, commandError("scan "+repo.Name+": git ls-files failed", out, code, err)
	}
	var files []string
	for _, f := range strings.Split(out, "\n") {
		if f = strings.TrimSpace(f); f == "" || !sourceExts[path.Ext(f)] || inSkippedDir(f) || ignored(repo.Name+"/"+f, ignore) {
			continue
		}
		files = append(files, f)
	}
	return files, nil
}

// runJscpd checks the host jscpd is the pinned version, runs it once over
// every repo's files (so it finds copies across repos), and reads its report.
func runJscpd(ctx context.Context, deps Deps, opts Options, absFiles []string) ([]Clone, error) {
	if len(absFiles) == 0 {
		return nil, nil
	}
	dir := opts.Repos[0].Path
	out, code, err := deps.Run(ctx, dir, "jscpd", "--version")
	if err != nil || code != 0 {
		return nil, commandError(fmt.Sprintf("scan: jscpd is not installed (want %s; install with `npm install -g --ignore-scripts jscpd@%s`)",
			opts.JscpdVersion, opts.JscpdVersion), out, code, err)
	}
	if got := strings.TrimSpace(out); got != "jscpd "+opts.JscpdVersion {
		return nil, fmt.Errorf("scan: jscpd version is %q, gate.yml pins %s", got, opts.JscpdVersion)
	}
	args := append([]string{"--reporters", "json", "--output", opts.WorkDir, "--absolute", "--silent"}, absFiles...)
	if out, code, err := deps.Run(ctx, dir, "jscpd", args...); err != nil || code != 0 {
		return nil, commandError("scan: jscpd failed", out, code, err)
	}
	data, err := deps.ReadFile(filepath.Join(opts.WorkDir, "jscpd-report.json"))
	if err != nil {
		return nil, fmt.Errorf("scan: read jscpd report: %w", err)
	}
	return parseJscpd(data, opts.Repos)
}

// compileIgnore turns "<repo>/<glob>" patterns into anchored regexps. "**"
// matches across directories, "*" and "?" within one path segment; every
// other character matches itself, so the result always compiles.
func compileIgnore(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		var b strings.Builder
		b.WriteString("^")
		for i := 0; i < len(p); i++ {
			switch {
			case strings.HasPrefix(p[i:], "**"):
				b.WriteString(".*")
				i++
			case p[i] == '*':
				b.WriteString("[^/]*")
			case p[i] == '?':
				b.WriteString("[^/]")
			default:
				b.WriteString(regexp.QuoteMeta(string(p[i])))
			}
		}
		b.WriteString("$")
		out = append(out, regexp.MustCompile(b.String()))
	}
	return out
}

func ignored(file string, ignore []*regexp.Regexp) bool {
	for _, re := range ignore {
		if re.MatchString(file) {
			return true
		}
	}
	return false
}

func inSkippedDir(f string) bool {
	for _, d := range skippedDirs {
		if strings.HasPrefix(f, d) || strings.Contains(f, "/"+d) {
			return true
		}
	}
	return false
}

// mergeMax keeps the larger value per key.
func mergeMax(into, from map[string]int) {
	for k, v := range from {
		if v > into[k] {
			into[k] = v
		}
	}
}

// jsonPart drops any lines `go run` or npx print before the JSON document.
func jsonPart(out string) string {
	if i := strings.IndexAny(out, "[{"); i > 0 {
		return out[i:]
	}
	return out
}

// commandError describes a command that could not start (wrapping err) or
// that exited non-zero (its exit code and first output line).
func commandError(what, out string, code int, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return fmt.Errorf("%s (exit %d): %s", what, code, firstLine(out))
}

// firstLine is the first non-empty line of s, for short error notes.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
