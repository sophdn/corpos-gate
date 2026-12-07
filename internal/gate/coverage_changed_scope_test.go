package gate

import (
	"context"
	"strings"
	"testing"
)

// changedScopeRunner fakes the command set runCoverage drives under
// changed_scope: git diff (what changed), `go list -e` (resolve), `go list -f`
// (dep graph), and `go tool cover` (the measured total). The go test run
// itself records its args and returns success.
func changedScopeRunner(cached, resolve, depGraph, coverTotal string) func(string, []string) (string, int, error) {
	return func(name string, args []string) (string, int, error) {
		switch {
		case name == "git":
			if containsArg(args, "--cached") {
				return cached, 0, nil
			}
			return "", 0, nil
		case name == "go" && len(args) > 0 && args[0] == "list" && containsArg(args, "-e"):
			return resolve, 0, nil
		case name == "go" && len(args) > 0 && args[0] == "list":
			return depGraph, 0, nil
		case name == "go" && len(args) > 0 && args[0] == "tool":
			return coverTotal, 0, nil
		}
		return "", 0, nil
	}
}

func goTestCall(t *testing.T, f *fakeRunner) recordedCall {
	t.Helper()
	for i := range f.calls {
		if f.calls[i].name == "go" && len(f.calls[i].args) > 0 && f.calls[i].args[0] == "test" {
			return f.calls[i]
		}
	}
	t.Fatalf("no `go test` call recorded; calls=%v", f.calls)
	return recordedCall{}
}

// changedScopeCoverageCfg enables pre-commit coverage over ./... with a 95
// floor and changed_scope on.
func changedScopeCoverageCfg() *Config {
	return goCfg(map[string]CheckConfig{"coverage": {
		Enabled: true, Tier: "pre-commit", Floor: 95, Scope: "./...", ChangedScope: true,
	}})
}

// At pre-commit with changed_scope, coverage runs ONLY the changed packages
// plus their dependents, and the whole-repo aggregate floor is deferred to the
// full pre-push run — so a sub-aggregate total does not fail the commit gate.
func TestCoverageChangedScope_AtPreCommit(t *testing.T) {
	cfg := changedScopeCoverageCfg()
	f := &fakeRunner{respond: changedScopeRunner(
		"go/internal/foo/a.go\n", // foo staged
		"m/internal/foo\n",       // resolves
		"m/internal/foo\t\nm/internal/bar\tm/internal/foo\n", // bar depends on foo
		"total:\t(statements)\t40.0%\n",                      // below the 95 aggregate
	)}
	r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.env("/repo"))
	if !r.OK {
		t.Fatalf("changed-scope run should pass despite a sub-aggregate total (aggregate deferred): %+v", r)
	}
	if !strings.Contains(r.Output, "deferred to the full pre-push run") {
		t.Fatalf("expected the aggregate-deferred note; got: %q", r.Output)
	}
	tc := goTestCall(t, f)
	if containsArg(tc.args, "./...") {
		t.Fatalf("changed-scope test must not run the full ./...: %v", tc.args)
	}
	if !containsArg(tc.args, "m/internal/foo") || !containsArg(tc.args, "m/internal/bar") {
		t.Fatalf("changed-scope test should cover foo + its dependent bar: %v", tc.args)
	}
}

// With nothing Go changed, a changed-scope pre-commit run SKIPs rather than
// running the whole suite.
func TestCoverageChangedScope_SkipsWhenNothingChanged(t *testing.T) {
	cfg := changedScopeCoverageCfg()
	f := &fakeRunner{respond: changedScopeRunner("", "", "", "")}
	r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.env("/repo"))
	if !r.OK || !r.Skipped {
		t.Fatalf("expected skip when nothing Go changed: %+v", r)
	}
	for _, c := range f.calls {
		if c.name == "go" && len(c.args) > 0 && c.args[0] == "test" {
			t.Fatalf("no go test should run when nothing changed; got %v", c.args)
		}
	}
}

// changed_scope is a PRE-COMMIT narrowing only. At pre-push the check runs the
// full ./... scope and enforces the whole-repo aggregate floor as before, so a
// cumulative-tier merge run is unaffected.
func TestCoverageChangedScope_IgnoredAtPrePush(t *testing.T) {
	cfg := goCfg(map[string]CheckConfig{"coverage": {
		Enabled: true, Tier: "pre-push", Floor: 95, Scope: "./...", ChangedScope: true,
	}})
	f := &fakeRunner{respond: changedScopeRunner(
		"go/internal/foo/a.go\n",
		"m/internal/foo\n",
		"m/internal/foo\t\n",
		"total:\t(statements)\t40.0%\n", // below 95 → must FAIL at pre-push
	)}
	r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.prePushEnv())
	if r.OK {
		t.Fatalf("pre-push run must enforce the full aggregate floor: %+v", r)
	}
	if !strings.Contains(r.Output, "< 95") {
		t.Fatalf("expected an aggregate floor breach at pre-push; got: %q", r.Output)
	}
	tc := goTestCall(t, f)
	if !containsArg(tc.args, "./...") {
		t.Fatalf("pre-push run must use the full ./... scope: %v", tc.args)
	}
}

// changedScopeAtPreCommitCfg is a go config whose coverage check is
// registered at pre-commit with changed_scope over the full ./... scope.
func changedScopeAtPreCommitCfg() *Config {
	return goCfg(map[string]CheckConfig{"coverage": {
		Enabled: true, Tier: "pre-commit", Floor: 40, Scope: "./...", ChangedScope: true,
	}})
}

// TestCoverageChangedScope_RunAtPrePushIsFull is the regression for bug
// coverage-changed-scope-applies-at-every-tier-so-merge-and-ci-skip-all-tests.
// The coverage check is REGISTERED at pre-commit, but when the gate RUNS at
// pre-push (the merge gate, CI) it must cover the full configured scope. It used
// to read the check's registered tier, so a clean checkout (nothing changed)
// skipped the whole suite at pre-push.
func TestCoverageChangedScope_RunAtPrePushIsFull(t *testing.T) {
	cfg := changedScopeAtPreCommitCfg()
	f := &fakeRunner{respond: changedScopeRunner(
		"", // a clean checkout: nothing staged
		"", "", "total:\t(statements)\t90.0%\n",
	)}
	results, ok, err := Run(context.Background(), cfg, TierPrePush, f.env("/repo"), nil)
	if err != nil || !ok {
		t.Fatalf("pre-push run: ok=%v err=%v results=%+v", ok, err, results)
	}
	var cov Result
	for _, r := range results {
		if r.Name == "coverage" {
			cov = r
		}
	}
	if cov.Skipped {
		t.Fatalf("coverage SKIPPED at pre-push: the merge gate and CI would run no tests: %+v", cov)
	}
	call := goTestCall(t, f)
	if !containsArg(call.args, "./...") {
		t.Fatalf("pre-push coverage must run the full scope ./..., got %v", call.args)
	}
}

// TestCoverageChangedScope_RunAtPreCommitStaysScoped: a pre-commit RUN keeps
// the changed-package scoping (the clean case still skips: nothing to test).
func TestCoverageChangedScope_RunAtPreCommitStaysScoped(t *testing.T) {
	cfg := changedScopeAtPreCommitCfg()
	f := &fakeRunner{respond: changedScopeRunner("", "", "", "")}
	results, _, err := Run(context.Background(), cfg, TierPreCommit, f.env("/repo"), nil)
	if err != nil {
		t.Fatalf("pre-commit run: %v", err)
	}
	for _, r := range results {
		if r.Name == "coverage" && !r.Skipped {
			t.Fatalf("a clean pre-commit run should skip the scoped coverage: %+v", r)
		}
	}
}
