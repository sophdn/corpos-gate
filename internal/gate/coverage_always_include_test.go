package gate

import (
	"context"
	"testing"
)

// A scoped pre-commit run covers only the changed packages and their
// dependents, so a repo-wide guard test (one that lives in a single package but
// scans every Go file) would never run on a commit that touched another
// package, and would fail only later in the full pre-push run. always_include
// packages join every scoped run.
func TestCoverageChangedScope_AlwaysIncludesGuardPackages(t *testing.T) {
	cfg := goCfg(map[string]CheckConfig{"coverage": {
		Enabled: true, Tier: "pre-commit", Floor: 95, Scope: "./...", ChangedScope: true,
		AlwaysInclude: []string{"./internal/guard"},
	}})
	f := &fakeRunner{respond: changedScopeRunner(
		"go/internal/foo/a.go\n",
		"m/internal/foo\n",
		"m/internal/foo\t\n",
		"total:\t(statements)\t96.0%\n",
	)}
	r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.env("/repo"))
	if !r.OK {
		t.Fatalf("run: %+v", r)
	}
	tc := goTestCall(t, f)
	if !containsArg(tc.args, "m/internal/foo") || !containsArg(tc.args, "./internal/guard") {
		t.Fatalf("a scoped run must cover the changed package and the always_include guard: %v", tc.args)
	}

	// Nothing Go changed: still a skip, not a guard-only run.
	f = &fakeRunner{respond: changedScopeRunner("", "", "", "")}
	if r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.env("/repo")); !r.Skipped {
		t.Fatalf("expected a skip when nothing Go changed: %+v", r)
	}
}
