package main

// Last-run summary and first-failure logs.
//
// A gate run prints 9K-45K lines, and the detail of a failure scrolls away.
// After every run the gate writes <git-dir>/corpos-gate/last-run.json: the
// tier, each check's status and duration, the failing check, its first error
// lines, and any coverage shortfall with its margin. The run's final line
// names that file.
//
// A failing run also keeps its full output under
// <git-dir>/corpos-gate/failures/<tree>-<time>.log for failureRetention. When
// a later run with the same inputs passes, the gate prints a flake line naming
// the check and that log, so a fail-then-pass on an unchanged tree leaves
// evidence instead of being retried away.
//
// <git-dir> is the per-worktree git dir, so worktrees never share these files.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// failureRetention is how long a failure log is kept.
const failureRetention = 14 * 24 * time.Hour

// maxErrorLines caps the error lines copied into the summary.
const maxErrorLines = 30

// checkSummary is one check's line in last-run.json.
type checkSummary struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // PASS, FAIL, SKIP, ERROR, NOT-RUN
	DurationMS int64  `json:"duration_ms"`
	// Reason is why a SKIP check skipped (its output), so the summary tells a
	// real skip from a pass without timing the run.
	Reason string `json:"reason,omitempty"`
}

// shortfall is a coverage shortfall with its margin (percent - floor).
type shortfall struct {
	gate.CoverageShortfall
	Margin float64 `json:"margin"`
}

// flake is a saved failure of the same inputs that a passing run reproduced
// as a pass.
type flake struct {
	Check    string    `json:"check"`
	Log      string    `json:"log"`
	FailedAt time.Time `json:"failed_at"`
}

// lastRun is the last-run.json document.
type lastRun struct {
	Tier         string         `json:"tier"`
	Verdict      string         `json:"verdict"` // pass, fail, error, cached-pass
	Summary      string         `json:"summary"`
	Tree         string         `json:"tree,omitempty"`
	Key          string         `json:"key,omitempty"`
	StartedAt    time.Time      `json:"started_at"`
	FinishedAt   time.Time      `json:"finished_at"`
	DurationMS   int64          `json:"duration_ms"`
	CachedFrom   *time.Time     `json:"cached_from,omitempty"`
	Checks       []checkSummary `json:"checks"`
	FailingCheck string         `json:"failing_check,omitempty"`
	ErrorLines   []string       `json:"error_lines,omitempty"`
	Coverage     []shortfall    `json:"coverage_shortfalls,omitempty"`
	// CoveragePct and MutationScore are the run's coverage total and mutation
	// score as gate.ExtractMetrics parses them, -1 when the check did not run
	// or printed none, so a tool recording every run (a merge-gate trend)
	// reads them without parsing the log.
	CoveragePct   float64 `json:"coverage_pct"`
	MutationScore float64 `json:"mutation_score"`
	FailureLog    string  `json:"failure_log,omitempty"`
	Flakes        []flake `json:"flakes,omitempty"`
}

// summaryPath is this worktree's last-run.json.
func (g *gateRepo) summaryPath() string { return filepath.Join(g.stateDir(), "last-run.json") }

// failureDir holds this worktree's failure logs.
func (g *gateRepo) failureDir() string { return filepath.Join(g.stateDir(), "failures") }

// buildLastRun assembles the summary of a finished (non-cached) run.
func buildLastRun(tier gate.Tier, planned []gate.PlanEntry, results []gate.Result, ok bool, runErr error, verdict string) lastRun {
	lr := lastRun{Tier: tier.String(), Summary: verdict, Verdict: "pass"}
	lr.CoveragePct, lr.MutationScore = gate.ExtractMetrics(results)
	switch {
	case runErr != nil:
		lr.Verdict = "error"
	case !ok:
		lr.Verdict = "fail"
	}
	ran := map[string]bool{}
	for _, r := range results {
		ran[r.Name] = true
		cs := checkSummary{Name: r.Name, Status: resultStatus(r), DurationMS: r.Duration.Milliseconds()}
		if cs.Status == "SKIP" {
			cs.Reason = r.Output
		}
		if cs.Status == "FAIL" || cs.Status == "ERROR" {
			if lr.FailingCheck == "" {
				lr.FailingCheck = r.Name
				text := r.Output
				if r.Err != nil {
					text = r.Err.Error() + "\n" + text
				}
				lr.ErrorLines = errorLines(text, maxErrorLines)
				for _, s := range r.Shortfalls {
					lr.Coverage = append(lr.Coverage, shortfall{CoverageShortfall: s, Margin: round1(s.Percent - s.Floor)})
				}
			}
		}
		lr.Checks = append(lr.Checks, cs)
	}
	for _, e := range planned {
		if !ran[e.Name] {
			lr.Checks = append(lr.Checks, checkSummary{Name: e.Name, Status: "NOT-RUN"})
		}
	}
	return lr
}

// resultStatus maps a Result to its summary status.
func resultStatus(r gate.Result) string {
	switch {
	case r.Err != nil:
		return "ERROR"
	case r.Skipped:
		return "SKIP"
	case r.OK:
		return "PASS"
	default:
		return "FAIL"
	}
}

// round1 rounds to one decimal place, matching the gate's coverage output.
func round1(f float64) float64 {
	if f < 0 {
		return -float64(int64(-f*10+0.5)) / 10
	}
	return float64(int64(f*10+0.5)) / 10
}

// errorLineRE matches the lines that carry a failure's substance: go test's
// FAIL markers, panics, compiler and linter positions (file.go:12:3), error
// text, and coverage floor lines.
var errorLineRE = regexp.MustCompile(`(?i)(--- FAIL|^FAIL|panic:|\.go:\d+|error|fail|floor|below|undefined|expected|got )`)

// errorLines returns up to max lines of out that look like the failure's
// substance, in order. When nothing matches it falls back to the last max
// lines, so the summary is never empty for a failing check that printed
// anything.
func errorLines(out string, max int) []string {
	var all, hits []string
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), " \t\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		all = append(all, line)
		if errorLineRE.MatchString(line) {
			hits = append(hits, line)
		}
	}
	if len(hits) == 0 {
		if len(all) > max {
			return all[len(all)-max:]
		}
		return all
	}
	if len(hits) > max {
		return hits[:max]
	}
	return hits
}

// failureLogHeader prefixes every failure log; findFlakes parses it back.
const failureLogHeader = "# corpos-gate failure log"

// writeFailureLog saves a failing run's full output and returns its path.
func (g *gateRepo) writeFailureLog(in verdictInputs, key string, tier gate.Tier, failing string, output string, now time.Time) (string, error) {
	name := fmt.Sprintf("%s-%s.log", shortTree(in.Tree), now.UTC().Format("20060102T150405.000Z"))
	path := filepath.Join(g.failureDir(), name)
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n# key: %s\n# tree: %s\n# tier: %s\n# failed: %s\n# at: %s\n\n",
		failureLogHeader, key, in.Tree, tier, failing, now.UTC().Format(time.RFC3339))
	b.WriteString(output)
	if err := writeFileAtomic(path, []byte(b.String())); err != nil {
		return "", err
	}
	return path, nil
}

// shortTree is the tree prefix used in failure log names.
func shortTree(tree string) string {
	if len(tree) > 12 {
		return tree[:12]
	}
	if tree == "" {
		return "notree"
	}
	return tree
}

// findFlakes returns the saved failures whose key matches key, oldest first.
func (g *gateRepo) findFlakes(in verdictInputs, key string) []flake {
	matches, _ := filepath.Glob(filepath.Join(g.failureDir(), shortTree(in.Tree)+"-*.log"))
	var out []flake
	for _, path := range matches {
		hdr := readFailureHeader(path)
		if hdr["key"] != key {
			continue
		}
		at, _ := time.Parse(time.RFC3339, hdr["at"])
		out = append(out, flake{Check: hdr["failed"], Log: path, FailedAt: at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FailedAt.Before(out[j].FailedAt) })
	return out
}

// readFailureHeader parses the "# name: value" header of a failure log.
func readFailureHeader(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	hdr := map[string]string{}
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if first {
			first = false
			if line != failureLogHeader {
				return nil
			}
			continue
		}
		if !strings.HasPrefix(line, "# ") {
			break
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "# "), ": ")
		if ok {
			hdr[k] = v
		}
	}
	return hdr
}

// pruneFailures deletes failure logs older than failureRetention.
func (g *gateRepo) pruneFailures(now time.Time) {
	pruneOlder(g.failureDir(), ".log", failureRetention, now)
}

// runRecorder carries one run's cache and summary state through cmdRun.
type runRecorder struct {
	repo       *gateRepo
	configPath string
	tier       gate.Tier
	skip       []string
	envNames   []string
	readCache  bool
	writeCache bool
	started    time.Time
	now        func() time.Time
	inputs     verdictInputs
	haveInputs bool
}

// newRunRecorder resolves the git context of root. It returns nil when root
// is not in a git working tree; every method is nil-safe.
func newRunRecorder(root, configPath string, tier gate.Tier, skip, envNames []string, noCache bool, stderr io.Writer) *runRecorder {
	repo := resolveGateRepo(root)
	if repo == nil {
		return nil
	}
	ci := ciEnvironment()
	rr := &runRecorder{
		repo: repo, configPath: configPath, tier: tier, skip: skip, envNames: envNames,
		readCache: !noCache && !ci, writeCache: !ci,
		now: time.Now,
	}
	rr.started = rr.now()
	in, err := repo.inputs(configPath, skip, envNames)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: verdict cache off for this run: %v\n", err)
		return rr
	}
	rr.inputs, rr.haveInputs = in, true
	return rr
}

// cached reports a live pass record for this run's inputs, or nil.
func (rr *runRecorder) cached() *passRecord {
	if rr == nil || !rr.haveInputs || !rr.readCache {
		return nil
	}
	return rr.repo.lookupPass(rr.inputs, rr.tier, rr.now())
}

// serveCached reports whether a live pass record satisfies this run. When one
// does, it writes the cached summary and prints the PASS line. Nil-safe.
func (rr *runRecorder) serveCached(planned []gate.PlanEntry, stdout io.Writer) bool {
	if rr == nil {
		return false
	}
	hit := rr.cached()
	if hit == nil {
		return false
	}
	rr.finishCached(hit, planned, stdout)
	return true
}

// finishCached writes the summary of a run satisfied from the cache and
// prints the cached PASS line and the summary path.
func (rr *runRecorder) finishCached(rec *passRecord, planned []gate.PlanEntry, stdout io.Writer) {
	at := rec.PassedAt
	line := fmt.Sprintf("[corpos-gate] cached PASS from %s — tier=%s: this exact tree, gate.yml and gate binary passed at tier=%s; %d checks not re-run (tree %s)",
		at.Local().Format(time.RFC3339), rr.tier, rec.Tier, len(planned), shortTree(rr.inputs.Tree))
	fmt.Fprintln(stdout, line)
	lr := lastRun{
		Tier: rr.tier.String(), Verdict: "cached-pass", Summary: line,
		Tree: rr.inputs.Tree, Key: rec.Key, CachedFrom: &at,
		CoveragePct: -1, MutationScore: -1, // no check ran
	}
	for _, e := range planned {
		lr.Checks = append(lr.Checks, checkSummary{Name: e.Name, Status: "CACHED"})
	}
	rr.writeSummary(lr, stdout)
}

// finish records a completed run: the pass record or the failure log, the
// flake check, and the summary. It prints any flake and log lines, then the
// summary path as the run's final line.
func (rr *runRecorder) finish(planned []gate.PlanEntry, results []gate.Result, ok bool, runErr error, verdict, output string, stdout io.Writer) {
	if rr == nil {
		return
	}
	lr := buildLastRun(rr.tier, planned, results, ok, runErr, verdict)
	now := rr.now()
	rr.repo.prunePasses(now)
	rr.repo.pruneFailures(now)
	if rr.haveInputs {
		key := rr.inputs.key(rr.tier)
		lr.Tree, lr.Key = rr.inputs.Tree, key
		if ok && runErr == nil {
			rr.recordPass(planned, results, now, stdout)
			for _, f := range rr.repo.findFlakes(rr.inputs, key) {
				fmt.Fprintf(stdout, "[corpos-gate] flake on %s: this same tree failed at %s and passes now; saved log: %s\n",
					f.Check, f.FailedAt.Local().Format(time.RFC3339), f.Log)
				lr.Flakes = append(lr.Flakes, f)
			}
		} else {
			failing := lr.FailingCheck
			if failing == "" {
				failing = "(none)"
			}
			path, err := rr.repo.writeFailureLog(rr.inputs, key, rr.tier, failing, output, now)
			if err == nil {
				lr.FailureLog = path
				fmt.Fprintf(stdout, "[corpos-gate] full output of this failure kept for %d days: %s\n", int(failureRetention.Hours()/24), path)
			}
		}
	}
	rr.writeSummary(lr, stdout)
}

// recordPass stores the pass record, but only when the inputs did not change
// while the checks ran: a pass must be attributed to the tree it judged.
func (rr *runRecorder) recordPass(planned []gate.PlanEntry, results []gate.Result, now time.Time, stdout io.Writer) {
	if !rr.writeCache {
		return
	}
	for _, r := range results {
		if r.NoCache {
			fmt.Fprintf(stdout, "[corpos-gate] %s skipped (%s); this pass is not cached\n", r.Name, r.Output)
			return
		}
	}
	after, err := rr.repo.inputs(rr.configPath, rr.skip, rr.envNames)
	if err != nil || after != rr.inputs {
		fmt.Fprintln(stdout, "[corpos-gate] the tree changed while the gate ran; this pass is not cached")
		return
	}
	if err := rr.repo.storePass(rr.inputs, rr.tier, planned, now); err != nil {
		fmt.Fprintf(stdout, "[corpos-gate] could not cache this pass: %v\n", err)
	}
}

// writeSummary stamps the timing, writes last-run.json, and prints its path.
func (rr *runRecorder) writeSummary(lr lastRun, stdout io.Writer) {
	lr.StartedAt = rr.started.UTC()
	lr.FinishedAt = rr.now().UTC()
	lr.DurationMS = lr.FinishedAt.Sub(lr.StartedAt).Milliseconds()
	path := rr.repo.summaryPath()
	if err := writeJSONAtomic(path, lr); err != nil {
		fmt.Fprintf(stdout, "[corpos-gate] could not write the last-run summary: %v\n", err)
		return
	}
	fmt.Fprintf(stdout, "[corpos-gate] summary: %s\n", path)
}
