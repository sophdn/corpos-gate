package main

// The verdict cache, the last-run summary, and first-failure logs.
// Each test builds a throwaway git repo whose gate.yml holds only custom
// checks, so `run` executes hermetically. A check appends to a counter file
// OUTSIDE the repo, so a test can tell whether the checks ran without the
// counter itself changing the tree.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
	"github.com/sophdn/corpos-gate/internal/gitenv"
)

// gitRepo is a throwaway repo plus a scratch dir outside it.
type gitRepo struct {
	t       *testing.T
	dir     string
	scratch string
}

// newGitRepo creates a repo with a gate.yml built from checks (YAML list
// items under custom:) and one commit.
func newGitRepo(t *testing.T, checks string) *gitRepo {
	t.Helper()
	t.Setenv("CI", "")
	isolateGit(t)
	r := &gitRepo{t: t, dir: t.TempDir(), scratch: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.write("gate.yml", "stack: shell\nunits:\n  - dir: .\ncustom:\n"+strings.ReplaceAll(checks, "@S", r.scratch))
	r.write("tracked.txt", "one\n")
	r.git("add", "-A")
	r.git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")
	return r
}

func (r *gitRepo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r *gitRepo) write(name, body string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// run runs `corpos-gate run` against the repo's gate.yml.
func (r *gitRepo) run(args ...string) (int, string) {
	r.t.Helper()
	return runIn(r.t, filepath.Join(r.dir, "gate.yml"), args...)
}

func runIn(t *testing.T, cfg string, args ...string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := runCLI(append([]string{"run", "--config", cfg}, args...), &out, &errb)
	return code, out.String() + errb.String()
}

// count reads how many times the counting check ran.
func (r *gitRepo) count() int {
	raw, err := os.ReadFile(filepath.Join(r.scratch, "count"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Count(string(raw), "x")
}

// summary reads the repo's last-run.json.
func (r *gitRepo) summary(gitDir string) lastRun {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join(gitDir, "corpos-gate", "last-run.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	var lr lastRun
	if err := json.Unmarshal(raw, &lr); err != nil {
		r.t.Fatal(err)
	}
	return lr
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

const countingChecks = `  - { name: counted, cmd: "echo x >> @S/count", tier: pre-commit }
  - { name: push-only, cmd: "true", tier: pre-push }
`

// [1] A re-run on an unchanged tree prints a cached PASS and runs nothing.
func TestCachedPassOnUnchangedTree(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	code, out := r.run("--tier=pre-push")
	if code != 0 || r.count() != 1 {
		t.Fatalf("first run: code %d count %d\n%s", code, r.count(), out)
	}
	if !strings.HasPrefix(lastLine(out), "[corpos-gate] summary: ") {
		t.Fatalf("the last line must name the summary file:\n%s", out)
	}
	code, out = r.run("--tier=pre-push")
	if code != 0 || !strings.Contains(out, "cached PASS from") {
		t.Fatalf("second run should be a cached PASS: code %d\n%s", code, out)
	}
	if r.count() != 1 {
		t.Fatalf("a cached run must not run checks; count = %d", r.count())
	}
	if lr := r.summary(filepath.Join(r.dir, ".git")); lr.Verdict != "cached-pass" || lr.CachedFrom == nil || len(lr.Checks) != 2 {
		t.Fatalf("cached summary = %+v", lr)
	}
}

// A same-size edit made in the same second as the last index write is only
// visible to git's racy-entry check, which compares an entry's mtime with the
// index file's own mtime. The temp-index copy must keep the real index's
// mtime, or git trusts the stale stat data and the edit reuses the old pass
// (seen once in CI as a TestCacheInvalidation flake). trustctime is off and
// every timestamp is pinned so the race is exact, not timing-dependent.
func TestCacheSeesRacySameSizeEdit(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	r.git("config", "core.trustctime", "false")
	if code, out := r.run("--tier=pre-push"); code != 0 || r.count() != 1 {
		t.Fatalf("first run: code %d count %d\n%s", code, r.count(), out)
	}
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	tracked := filepath.Join(r.dir, "tracked.txt")
	pin := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	pin(tracked)
	r.git("update-index", "--refresh")
	pin(filepath.Join(r.dir, ".git", "index"))
	r.write("tracked.txt", "two\n")
	pin(tracked)

	if code, out := r.run("--tier=pre-push"); code != 0 || r.count() != 2 {
		t.Fatalf("racy same-size edit reused the cached pass: code %d count %d\n%s", code, r.count(), out)
	}
}

// [1] Any tracked change, a new untracked file, a staged change, a gate.yml
// change, or a different skip set invalidates the cache.
func TestCacheInvalidation(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	want := 0
	step := func(label string, args ...string) {
		t.Helper()
		want++
		if code, out := r.run(append([]string{"--tier=pre-push"}, args...)...); code != 0 || r.count() != want {
			t.Fatalf("%s: code %d count %d want %d\n%s", label, code, r.count(), want, out)
		}
	}
	step("first run")
	r.write("tracked.txt", "two\n")
	step("tracked edit")
	r.write("new.txt", "untracked\n")
	step("untracked file")
	r.git("add", "new.txt")
	step("staged change (index tree)")
	r.write("gate.yml", "stack: shell\nunits:\n  - dir: .\ncustom:\n"+strings.ReplaceAll(countingChecks, "@S", r.scratch)+"# edit\n")
	step("gate.yml edit")
	step("skip set", "--skip=push-only")
	// And with nothing changed, the last state is cached.
	if _, out := r.run("--tier=pre-push", "--skip=push-only"); !strings.Contains(out, "cached PASS") || r.count() != want {
		t.Fatalf("unchanged re-run should be cached:\n%s", out)
	}
}

// A pass at a wider tier satisfies a narrower one (tiers are a superset), not
// the reverse.
func TestCacheTierSuperset(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	r.run("--tier=pre-commit")
	if _, out := r.run("--tier=pre-push"); strings.Contains(out, "cached PASS") {
		t.Fatalf("a pre-commit pass must not satisfy pre-push:\n%s", out)
	}
	if _, out := r.run("--tier=pre-commit"); !strings.Contains(out, "cached PASS") || !strings.Contains(out, "passed at tier=pre-") {
		t.Fatalf("a pass should satisfy pre-commit:\n%s", out)
	}
}

// --no-cache forces a run (and still records the pass); CI never reads or
// writes the cache.
func TestCacheBypasses(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	r.run("--tier=pre-push")
	if _, out := r.run("--tier=pre-push", "--no-cache"); strings.Contains(out, "cached PASS") || r.count() != 2 {
		t.Fatalf("--no-cache must run the checks:\n%s", out)
	}
	t.Setenv("CI", "true")
	if _, out := r.run("--tier=pre-push"); strings.Contains(out, "cached PASS") || r.count() != 3 {
		t.Fatalf("CI must run the checks:\n%s", out)
	}
	r.write("tracked.txt", "ci-only\n")
	r.run("--tier=pre-push")
	t.Setenv("CI", "")
	if _, out := r.run("--tier=pre-push"); strings.Contains(out, "cached PASS") {
		t.Fatalf("a CI run must not write the cache:\n%s", out)
	}
}

const flakyChecks = `  - { name: ok-first, cmd: "true", tier: pre-commit }
  - { name: flaky, cmd: "if [ -e @S/fail ]; then echo 'x_test.go:12: expected 1, got 2'; echo '--- FAIL: TestX (0.00s)'; exit 1; fi", tier: pre-commit }
  - { name: after, cmd: "true", tier: pre-commit }
`

// [2][3] A failure is never cached, writes a summary that names the failing
// check and its error lines, and keeps the full output; a later pass on the
// same tree prints a flake line naming the check and that log.
func TestFailureSummaryLogAndFlake(t *testing.T) {
	r := newGitRepo(t, flakyChecks)
	if err := os.WriteFile(filepath.Join(r.scratch, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := r.run("--tier=pre-commit")
	if code != 1 {
		t.Fatalf("flaky run should fail:\n%s", out)
	}
	first := r.summary(filepath.Join(r.dir, ".git")).FailureLog
	time.Sleep(5 * time.Millisecond) // a distinct log name
	code, out = r.run("--tier=pre-commit")
	if code != 1 {
		t.Fatalf("a failure must never be cached:\n%s", out)
	}
	if !strings.HasPrefix(lastLine(out), "[corpos-gate] summary: ") {
		t.Fatalf("a failed run's last line must name the summary file:\n%s", out)
	}
	lr := r.summary(filepath.Join(r.dir, ".git"))
	if lr.Verdict != "fail" || lr.FailingCheck != "flaky" || lr.FailureLog == "" {
		t.Fatalf("fail summary = %+v", lr)
	}
	if strings.Join(lr.ErrorLines, "\n") != "x_test.go:12: expected 1, got 2\n--- FAIL: TestX (0.00s)" {
		t.Fatalf("error lines = %q", lr.ErrorLines)
	}
	var statuses []string
	for _, c := range lr.Checks {
		statuses = append(statuses, c.Name+"="+c.Status)
	}
	if got := strings.Join(statuses, " "); got != "ok-first=PASS flaky=FAIL after=NOT-RUN" {
		t.Fatalf("check statuses = %s", got)
	}
	log, err := os.ReadFile(lr.FailureLog)
	if err != nil || !strings.Contains(string(log), "--- FAIL: TestX") || !strings.Contains(string(log), "# failed: flaky") {
		t.Fatalf("failure log %s: %v\n%s", lr.FailureLog, err, log)
	}
	if !strings.Contains(out, "full output of this failure kept for 14 days: "+lr.FailureLog) {
		t.Fatalf("the run should name the failure log:\n%s", out)
	}

	// A log of the same tree prefix but other inputs is not this run's flake.
	bogus := filepath.Join(filepath.Dir(first), shortTree(got0(t, r))+"-other.log")
	if err := os.WriteFile(bogus, []byte(failureLogHeader+"\n# key: other\n# failed: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Retry on the same tree: never served from the cache, and the pass is
	// flagged as a flake.
	if err := os.Remove(filepath.Join(r.scratch, "fail")); err != nil {
		t.Fatal(err)
	}
	code, out = r.run("--tier=pre-commit")
	if code != 0 || !strings.Contains(out, "[corpos-gate] flake on flaky: ") || !strings.Contains(out, "saved log: "+lr.FailureLog) {
		t.Fatalf("a fail-then-pass should print a flake line:\n%s", out)
	}
	got := r.summary(filepath.Join(r.dir, ".git"))
	if got.Verdict != "pass" || len(got.Flakes) != 2 || got.Flakes[0].Check != "flaky" || got.Flakes[0].Log != first {
		t.Fatalf("pass summary should list both failures, oldest first: %+v", got)
	}
}

// envChecks fails unless SIBLING_DIR is set, and declares it as an input:
// a check that reads a sibling checkout, in miniature.
const envChecks = `  - { name: types-freshness, cmd: "test -n \"$SIBLING_DIR\"", tier: pre-commit, env: [SIBLING_DIR] }
`

// A check that fails, then passes on the same tree only because a declared env input
// (SIBLING_DIR) changed, is not a flake. The env value is part of the
// verdict key, so a pass under one value also never serves a run under
// another from the cache.
func TestDeclaredEnvChangeIsNotAFlake(t *testing.T) {
	r := newGitRepo(t, envChecks)
	t.Setenv("SIBLING_DIR", "")
	if err := os.Unsetenv("SIBLING_DIR"); err != nil {
		t.Fatal(err)
	}
	if code, out := r.run("--tier=pre-commit"); code != 1 {
		t.Fatalf("unset SIBLING_DIR should fail:\n%s", out)
	}
	t.Setenv("SIBLING_DIR", filepath.Join(r.scratch, "sibling"))
	code, out := r.run("--tier=pre-commit")
	if code != 0 || strings.Contains(out, "flake on") {
		t.Fatalf("an env-driven pass must not be called a flake: code %d\n%s", code, out)
	}
	if got := r.summary(filepath.Join(r.dir, ".git")); got.Verdict != "pass" || len(got.Flakes) != 0 {
		t.Fatalf("pass summary should list no flakes: %+v", got)
	}
	// Same tree, other env value: the earlier pass is not reused.
	t.Setenv("SIBLING_DIR", "")
	if code, out := r.run("--tier=pre-commit"); code != 1 || strings.Contains(out, "cached PASS") {
		t.Fatalf("a pass under another env value must not be served from the cache: code %d\n%s", code, out)
	}
}

// envInputs records each declared variable as set (with a value digest) or
// unset, so set-but-empty and unset differ and no raw value is stored.
func TestEnvInputsDigest(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		env   map[string]string
		want  string
	}{
		// no declared names: empty, so keys of configs without env are unchanged
		{"none", nil, nil, ""},
		// unset is recorded as unset
		{"unset", []string{"A"}, nil, "A unset"},
		// set-but-empty differs from unset
		{"empty", []string{"A"}, map[string]string{"A": ""}, "A=e3b0c44298fc"},
		// names keep their (sorted) order, values are digests
		{"two", []string{"A", "B"}, map[string]string{"A": "x", "B": "secret"}, "A=2d711642b726,B=2bb80d537b1d"},
	}
	for _, tc := range cases {
		lookup := func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok }
		if got := envInputs(tc.names, lookup); got != tc.want {
			t.Errorf("%s: envInputs = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Each worktree keeps
// its own summary and failure logs, while the pass cache is shared, so an
// identical tree in another worktree is not re-gated.
func TestWorktreesKeepSeparateStateAndShareCache(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	wt := filepath.Join(t.TempDir(), "wt")
	r.git("worktree", "add", "-q", "-b", "side", wt)
	if code, out := r.run("--tier=pre-push"); code != 0 {
		t.Fatalf("main run: %s", out)
	}
	code, out := runIn(t, filepath.Join(wt, "gate.yml"), "--tier=pre-push")
	if code != 0 || !strings.Contains(out, "cached PASS") {
		t.Fatalf("an identical tree in another worktree should hit the shared cache:\n%s", out)
	}
	mainSummary := filepath.Join(r.dir, ".git", "corpos-gate", "last-run.json")
	wtSummary := filepath.Join(r.dir, ".git", "worktrees", "wt", "corpos-gate", "last-run.json")
	if !strings.HasSuffix(lastLine(out), wtSummary) {
		t.Fatalf("the worktree's summary must live in its own git dir (%s):\n%s", wtSummary, out)
	}
	main, _ := os.ReadFile(mainSummary)
	side, _ := os.ReadFile(wtSummary)
	if !strings.Contains(string(main), `"verdict": "pass"`) || !strings.Contains(string(side), `"verdict": "cached-pass"`) {
		t.Fatalf("summaries mixed:\nmain: %s\nworktree: %s", main, side)
	}
}

// A check that edits the tree while the gate runs leaves the pass uncached:
// the pass would otherwise be filed under a tree it never judged.
func TestTreeChangedDuringRunIsNotCached(t *testing.T) {
	r := newGitRepo(t, `  - { name: mutate, cmd: "date +%s%N >> tracked.txt", tier: pre-commit }
`)
	code, out := r.run("--tier=pre-commit")
	if code != 0 || !strings.Contains(out, "the tree changed while the gate ran") {
		t.Fatalf("expected the not-cached note:\n%s", out)
	}
}

// Outside a git repo the cache and summary are off and the run is unchanged.
func TestNoGitRepoMeansNoRecorder(t *testing.T) {
	isolateGit(t)
	if rr := newRunRecorder(t.TempDir(), "gate.yml", gate.TierPrePush, nil, nil, false, &bytes.Buffer{}); rr != nil {
		t.Fatalf("non-git dir should yield no recorder: %+v", rr)
	}
	var nilRec *runRecorder
	if nilRec.cached() != nil {
		t.Fatal("nil recorder cached() must be nil")
	}
	nilRec.finish(nil, nil, true, nil, "", "", &bytes.Buffer{})
}

// When the inputs cannot be computed the run proceeds uncached, still writing
// its summary.
func TestInputsErrorDisablesCacheOnly(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	var errb, out bytes.Buffer
	rr := newRunRecorder(r.dir, filepath.Join(r.dir, "missing.yml"), gate.TierPrePush, nil, nil, false, &errb)
	if rr == nil || rr.haveInputs || !strings.Contains(errb.String(), "verdict cache off") {
		t.Fatalf("recorder = %+v, stderr %q", rr, errb.String())
	}
	if rr.cached() != nil {
		t.Fatal("no inputs, no cache hit")
	}
	rr.finish(nil, nil, true, nil, "v", "", &out)
	if !strings.Contains(out.String(), "summary: ") {
		t.Fatalf("summary still written: %s", out.String())
	}
}

// An infrastructure error is summarized as verdict "error" and logged.
func TestFinishRecordsInfraError(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	var out bytes.Buffer
	rr := newRunRecorder(r.dir, filepath.Join(r.dir, "gate.yml"), gate.TierPreCommit, nil, nil, false, &out)
	results := []gate.Result{{Name: "broken", Err: errors.New("exec: not found"), Output: "partial"}}
	rr.finish([]gate.PlanEntry{{Name: "broken"}}, results, false, errors.New("check broken could not run"), "[corpos-gate] ERROR", "log body", &out)
	lr := r.summary(filepath.Join(r.dir, ".git"))
	if lr.Verdict != "error" || lr.FailingCheck != "broken" || lr.Checks[0].Status != "ERROR" || lr.ErrorLines[0] != "exec: not found" {
		t.Fatalf("error summary = %+v", lr)
	}
	if lr.FailureLog == "" {
		t.Fatal("an infra error keeps its log")
	}
}

func TestBuildLastRunCoverageShortfalls(t *testing.T) {
	results := []gate.Result{
		{Name: "skipped", OK: true, Skipped: true},
		{Name: "coverage", Output: "1 package(s) below the 95% per-package floor:\n   90.0% (min 95%)  m/a",
			Shortfalls: []gate.CoverageShortfall{{Package: "m/a", Percent: 90.04, Floor: 95}, {Package: gate.AggregateCoverage, Percent: 96.26, Floor: 95}}},
	}
	lr := buildLastRun(gate.TierPrePush, nil, results, false, nil, "v")
	if lr.Checks[0].Status != "SKIP" || lr.FailingCheck != "coverage" || len(lr.Coverage) != 2 {
		t.Fatalf("lastRun = %+v", lr)
	}
	if lr.Coverage[0].Margin != -5 || lr.Coverage[1].Margin != 1.3 {
		t.Fatalf("margins = %v, %v", lr.Coverage[0].Margin, lr.Coverage[1].Margin)
	}
}

func TestErrorLines(t *testing.T) {
	if got := errorLines("a\n\nb\nc\n", 2); strings.Join(got, ",") != "b,c" {
		t.Fatalf("fallback should keep the last lines: %q", got)
	}
	if got := errorLines("a\nb\n", 5); strings.Join(got, ",") != "a,b" {
		t.Fatalf("short fallback: %q", got)
	}
	in := strings.Repeat("x.go:1: bad\n", 40)
	if got := errorLines(in, maxErrorLines); len(got) != maxErrorLines {
		t.Fatalf("cap: %d", len(got))
	}
}

func TestNormalizedBinaryHash(t *testing.T) {
	a := normalizedBinaryHash([]byte("head-abcdef12-1700000000-tail"), "abcdef12", "1700000000")
	b := normalizedBinaryHash([]byte("head-98765432-1800000000-tail"), "98765432", "1800000000")
	if a != b {
		t.Fatal("builds differing only in stamps must hash alike")
	}
	if c := normalizedBinaryHash([]byte("HEAD-98765432-1800000000-tail"), "98765432", "1800000000"); c == b {
		t.Fatal("a real byte change must change the hash")
	}
	// Default (unstamped) values are not blanked.
	if normalizedBinaryHash([]byte("x0y"), "unversioned", "0") == normalizedBinaryHash([]byte("x1y"), "unversioned", "0") {
		t.Fatal("unstamped builds hash raw bytes")
	}
	// The ELF build-ID notes are blanked: the running test binary hashes the
	// same with its note bytes scrambled.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	off := bytes.Index(raw, []byte("Go\x00\x00"))
	if off < 0 {
		t.Skip("no Go build-ID note in this binary")
	}
	scrambled := append([]byte(nil), raw...)
	scrambled[off+8] ^= 0xff
	if normalizedBinaryHash(raw) != normalizedBinaryHash(scrambled) {
		t.Fatal("the build-ID note must not affect the hash")
	}
	if id, err := binaryID(); err != nil || len(id) != 64 {
		t.Fatalf("binaryID = %q, %v", id, err)
	}
}

func TestLookupPassDropsStaleAndCorrupt(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	g := mustGateRepo(t, r.dir)
	in := verdictInputs{Tree: "t"}
	now := time.Now()
	if err := g.storePass(in, gate.TierPrePush, nil, now.Add(-passTTL-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.passDir(), in.key(gate.TierCI)+".json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := g.lookupPass(in, gate.TierPrePush, now); rec != nil {
		t.Fatalf("stale/corrupt records must not satisfy a run: %+v", rec)
	}
	if left, _ := os.ReadDir(g.passDir()); len(left) != 0 {
		t.Fatalf("stale and corrupt records should be deleted, left %d", len(left))
	}
}

func TestPruneOlderAndHeaders(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.log")
	keep := filepath.Join(dir, "new.log")
	other := filepath.Join(dir, "old.txt")
	for _, p := range []string{old, keep, other} {
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.log"), 0o755); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-failureRetention - time.Hour)
	for _, p := range []string{old, other} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	pruneOlder(dir, ".log", failureRetention, time.Now())
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old log should be pruned")
	}
	for _, p := range []string{keep, other} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s should be kept: %v", p, err)
		}
	}
	pruneOlder(filepath.Join(dir, "absent"), ".log", time.Hour, time.Now())
	if readFailureHeader(keep) != nil || readFailureHeader(filepath.Join(dir, "absent")) != nil {
		t.Fatal("a non-failure-log file has no header")
	}
	if shortTree("") != "notree" || shortTree("abc") != "abc" {
		t.Fatal("shortTree")
	}
	if round1(-1.26) != -1.3 {
		t.Fatalf("round1(-1.26) = %v", round1(-1.26))
	}
}

func TestWriteFailures(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(filepath.Join(blocker, "x.json"), nil); err == nil {
		t.Fatal("writing under a file must fail")
	}
	g := &gateRepo{gitDir: blocker, commonDir: blocker}
	var out bytes.Buffer
	rr := &runRecorder{repo: g, now: time.Now, haveInputs: true, writeCache: true}
	rr.writeSummary(lastRun{}, &out)
	if !strings.Contains(out.String(), "could not write the last-run summary") {
		t.Fatalf("summary write failure should be reported: %s", out.String())
	}
	if _, err := g.writeFailureLog(verdictInputs{}, "k", gate.TierPreCommit, "c", "", time.Now()); err == nil {
		t.Fatal("failure log under a file must fail")
	}
}

func TestCIEnvironment(t *testing.T) {
	for v, want := range map[string]bool{"": false, "false": false, "0": false, "true": true, "1": true} {
		t.Setenv("CI", v)
		if got := ciEnvironment(); got != want {
			t.Errorf("CI=%q: got %v", v, got)
		}
	}
}

// got0 returns the repo's current summary tree.
func got0(t *testing.T, r *gitRepo) string {
	t.Helper()
	return r.summary(filepath.Join(r.dir, ".git")).Tree
}

// A fresh repo with no index and no commit still yields inputs.
func TestInputsOnFreshRepo(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	cfg := filepath.Join(dir, "gate.yml")
	if err := os.WriteFile(cfg, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	in, err := mustGateRepo(t, dir).inputs(cfg, []string{"b", "a"}, nil)
	if err != nil || in.HeadTree != "unborn" || in.Tree == "" || in.Skip != "a,b" {
		t.Fatalf("inputs = %+v, %v", in, err)
	}
	// An index path git cannot read (here a directory) is an error.
	t.Setenv("GIT_INDEX_FILE", t.TempDir())
	if _, err := mustGateRepo(t, dir).inputs(cfg, nil, nil); err == nil {
		t.Fatal("an unreadable index must fail the inputs")
	}
	if _, err := binaryIDOf(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("a missing binary must fail")
	}
}

// A check that cannot run inside a git repo is summarized as an error.
func TestCmdRunInfraErrorInRepo(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	r.write("gate.yml", "stack: go\nunits:\n  - dir: no-such-dir\nchecks:\n  vet: { enabled: true, tier: pre-commit }\n")
	code, out := r.run("--tier=pre-commit")
	if code != 1 || !strings.Contains(out, "could not run") {
		t.Fatalf("infra error: code %d\n%s", code, out)
	}
	if lr := r.summary(filepath.Join(r.dir, ".git")); lr.Verdict != "error" || lr.FailingCheck != "vet" {
		t.Fatalf("summary = %+v", lr)
	}
}

// An error before any check ran logs "(none)"; a failed cache write is
// reported, not fatal.
func TestFinishEdgeCases(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	var out bytes.Buffer
	cfg := filepath.Join(r.dir, "gate.yml")
	rr := newRunRecorder(r.dir, cfg, gate.TierPreCommit, nil, nil, false, &out)
	if rr == nil {
		t.Fatal("a git repo must give a recorder")
	}
	rr.finish(nil, nil, false, errors.New("boom"), "v", "", &out)
	log, err := os.ReadFile(r.summary(filepath.Join(r.dir, ".git")).FailureLog)
	if err != nil || !strings.Contains(string(log), "# failed: (none)") {
		t.Fatalf("log: %v\n%s", err, log)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rr.repo = &gateRepo{top: r.dir, gitDir: filepath.Join(r.dir, ".git"), commonDir: blocker}
	out.Reset()
	rr.recordPass(nil, nil, time.Now(), &out)
	if !strings.Contains(out.String(), "could not cache this pass") {
		t.Fatalf("cache write failure should be reported: %s", out.String())
	}
}

// last-run.json carries the coverage total and mutation score parsed from the
// checks' output, so a tool recording every run has them.
func TestBuildLastRunMetrics(t *testing.T) {
	results := []gate.Result{
		{Name: "coverage", OK: true, Output: "coverage 96.3% >= 95% floor"},
		{Name: "mutation", OK: true, Report: true, Output: "The mutation score is 0.812000"},
	}
	lr := buildLastRun(gate.TierPrePush, nil, results, true, nil, "v")
	if lr.CoveragePct != 96.3 || lr.MutationScore != 0.812 {
		t.Fatalf("metrics = (%v, %v), want (96.3, 0.812)", lr.CoveragePct, lr.MutationScore)
	}
	lr = buildLastRun(gate.TierPreCommit, nil, []gate.Result{{Name: "build", OK: true}}, true, nil, "v")
	if lr.CoveragePct != -1 || lr.MutationScore != -1 {
		t.Fatalf("absent metrics = (%v, %v), want -1 sentinels", lr.CoveragePct, lr.MutationScore)
	}
	raw, err := json.Marshal(lr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"coverage_pct":-1`) || !strings.Contains(string(raw), `"mutation_score":-1`) {
		t.Fatalf("summary JSON lacks the metric fields: %s", raw)
	}
}

// mustGateRepo resolves dir's git context and fails the test outside a repo.
func mustGateRepo(t *testing.T, dir string) *gateRepo {
	t.Helper()
	g := resolveGateRepo(dir)
	if g == nil {
		t.Fatalf("%s is not in a git working tree", dir)
	}
	return g
}

// A custom check that prints a GATE-SKIP: line shows as SKIP with its
// reason, last-run.json records the reason, and the run is not cached as a
// pass, so the next run of the same tree runs the check again.
func TestCustomSkipIsReportedAndNotCached(t *testing.T) {
	r := newGitRepo(t, `  - { name: counted, cmd: "echo x >> @S/count; echo 'GATE-SKIP: node_modules missing'", tier: pre-commit }
`)
	code, out := r.run("--tier=pre-commit")
	if code != 0 || !strings.Contains(out, "counted ... SKIP") || !strings.Contains(out, "skipped: node_modules missing") {
		t.Fatalf("first run should SKIP with the reason: code %d\n%s", code, out)
	}
	if !strings.Contains(out, "this pass is not cached") {
		t.Fatalf("a custom skip must not be cached:\n%s", out)
	}
	lr := r.summary(filepath.Join(r.dir, ".git"))
	if len(lr.Checks) != 1 || lr.Checks[0].Status != "SKIP" || lr.Checks[0].Reason != "node_modules missing" {
		t.Fatalf("last-run.json should record the skip and its reason: %+v", lr.Checks)
	}
	if code, out = r.run("--tier=pre-commit"); code != 0 || strings.Contains(out, "cached PASS") || r.count() != 2 {
		t.Fatalf("second run must run the check again: code %d count %d\n%s", code, r.count(), out)
	}
}

// --only keeps the named checks and skips the rest of the tier, and
// is cached under its own key.
func TestRunOnly(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	code, out := r.run("--tier=pre-push", "--only=push-only")
	if code != 0 || r.count() != 0 || !strings.Contains(out, "push-only ... PASS") || !strings.Contains(out, "all 1 checks passed") {
		t.Fatalf("--only=push-only should run only push-only: code %d count %d\n%s", code, r.count(), out)
	}
	code, out = r.run("--tier=pre-push", "--only=push-only")
	if code != 0 || !strings.Contains(out, "cached PASS") {
		t.Fatalf("a repeat --only run should be a cached pass: %d\n%s", code, out)
	}
	// A full run is a different key and must run every check.
	if code, out = r.run("--tier=pre-push"); code != 0 || r.count() != 1 {
		t.Fatalf("a full run after --only must run counted: code %d count %d\n%s", code, r.count(), out)
	}
}

// isolateGit makes every git command in the test, the gate's own included,
// operate on the directory it is pointed at with no user or system config:
// the git context variables a hook exports are unset, and the global and
// system config files are /dev/null.
func isolateGit(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(gitenv.ContextVars, name) && !hasAnyPrefix(name, gitenv.IndexedPrefixes) {
			continue
		}
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
}

// hasAnyPrefix reports whether s starts with any of prefixes.
func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
