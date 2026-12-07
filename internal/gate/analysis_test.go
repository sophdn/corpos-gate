package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testDeadcodeVersion = "v0.50.0"
	testNilawayVersion  = "v0.0.0-20260918162853-acb8859b9031"
)

// TestAnalysisConfigValidation pins the config rules for the deadcode and
// nilaway checks: each needs its version pin when enabled, and every exemption
// needs a path and a reason.
func TestAnalysisConfigValidation(t *testing.T) {
	cases := []struct {
		name, yaml, wantErr string
	}{
		{"deadcode without pin", "deadcode: {enabled: true, tier: pre-commit}", "deadcode_version"},
		{"nilaway without pin", "nilaway: {enabled: true, tier: pre-commit}", "nilaway_version"},
		{"disabled without pin", "deadcode: {enabled: false, tier: pre-commit}", ""},
		{"exemption without reason", "deadcode: {enabled: true, tier: pre-commit, deadcode_version: v0.50.0, exemptions: [{path: internal/fs}]}", "reason"},
		{"exemption without path", "nilaway: {enabled: true, tier: pre-commit, nilaway_version: v1, exemptions: [{reason: r}]}", "path"},
		{"valid", "deadcode: {enabled: true, tier: pre-push, deadcode_version: v0.50.0, exemptions: [{path: internal/fs, reason: unmounted}]}\n  nilaway: {enabled: true, tier: pre-commit, nilaway_version: v1, report_only: true}", ""},
	}
	for _, c := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "gate.yml")
		body := "stack: go\nunits:\n  - dir: go\nchecks:\n  " + c.yaml + "\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(p)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: error = %v, want one naming %q", c.name, err, c.wantErr)
		}
	}
}

// TestAnalysisChecksRunAfterLint pins where the two checks sit in the go order.
func TestAnalysisChecksRunAfterLint(t *testing.T) {
	cfg := goCfg(map[string]CheckConfig{
		"build":    {Enabled: true, Tier: "pre-commit"},
		"nilaway":  {Enabled: true, Tier: "pre-commit", NilawayVersion: testNilawayVersion},
		"lint":     {Enabled: true, Tier: "pre-commit", GolangciVersion: "v2.14.0"},
		"deadcode": {Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion},
	})
	var names []string
	for _, c := range GoChecks(cfg) {
		names = append(names, c.Name())
	}
	if got := strings.Join(names, ","); got != "lint,deadcode,nilaway,build" {
		t.Fatalf("order = %s", got)
	}
}

// TestDeadcodeCommandAndFiltering pins the pinned command (run in the unit dir,
// with the unit's tags) and the exemption filter: a finding under an exempt path
// prefix is dropped, any other finding fails the check, and the failure lists
// only the unexempted findings.
func TestDeadcodeCommandAndFiltering(t *testing.T) {
	out := "internal/fs/read.go:10:6: unreachable func: Read\n" +
		"internal/fsx/x.go:3:6: unreachable func: X\n" +
		"internal/work/a.go:7:6: unreachable func: A\n"
	f := &fakeRunner{respond: func(string, []string) (string, int, error) { return out, 0, nil }}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion,
		Exemptions: []PathExemption{{Path: "internal/fs", Reason: "unmounted harness surface"}}}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": cc})), "deadcode").Run(context.Background(), f.env("/repo"))
	if len(f.calls) != 1 {
		t.Fatalf("want 1 call, got %d", len(f.calls))
	}
	call := f.calls[0]
	if call.dir != "/repo/go" || call.name != "go" ||
		strings.Join(call.args, " ") != "run golang.org/x/tools/cmd/deadcode@"+testDeadcodeVersion+" -tags sqlite_fts5 ./..." {
		t.Fatalf("command = %s %s %v", call.dir, call.name, call.args)
	}
	if r.OK {
		t.Fatalf("unexempted findings must fail: %+v", r)
	}
	if strings.Contains(r.Output, "internal/fs/read.go") {
		t.Errorf("an exempt finding must be dropped from the output:\n%s", r.Output)
	}
	for _, want := range []string{"internal/fsx/x.go:3:6", "internal/work/a.go:7:6", "2 unreachable", "1 exempt"} {
		if !strings.Contains(r.Output, want) {
			t.Errorf("output lacks %q:\n%s", want, r.Output)
		}
	}
}

// TestDeadcodeAllExemptPasses: when every finding is exempt the check passes and
// says how many it set aside.
func TestDeadcodeAllExemptPasses(t *testing.T) {
	f := &fakeRunner{respond: func(string, []string) (string, int, error) {
		return "internal/fs/read.go:10:6: unreachable func: Read\n", 0, nil
	}}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion,
		Exemptions: []PathExemption{{Path: "internal/fs/", Reason: "r"}}}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": cc})), "deadcode").Run(context.Background(), f.env("/repo"))
	if !r.OK || !strings.Contains(r.Output, "1 exempt") {
		t.Fatalf("all-exempt should pass and report the count: %+v", r)
	}
}

// TestDeadcodeIgnoresGoCommandNotices: on a cold module cache `go run` prints
// "go: downloading ..." into the same output. Those lines are not findings
// (a cold module cache in CI).
func TestDeadcodeIgnoresGoCommandNotices(t *testing.T) {
	f := &fakeRunner{respond: func(string, []string) (string, int, error) {
		return "go: downloading golang.org/x/telemetry v0.0.0-20260908163034-4bcc4b2ee518\n" +
			"internal/fs/read.go:10:6: unreachable func: Read\n", 0, nil
	}}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion,
		Exemptions: []PathExemption{{Path: "internal/fs", Reason: "r"}}}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": cc})), "deadcode").Run(context.Background(), f.env("/repo"))
	if !r.OK || !strings.Contains(r.Output, "1 exempt") {
		t.Fatalf("a go command notice must not count as a finding: %+v", r)
	}
}

// TestDeadcodeUnrecognisedLineFails: a line that is neither a finding nor a go
// command notice fails the check, so a changed output format cannot pass
// silently.
func TestDeadcodeUnrecognisedLineFails(t *testing.T) {
	f := &fakeRunner{respond: func(string, []string) (string, int, error) {
		return "something unexpected\n", 0, nil
	}}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": cc})), "deadcode").Run(context.Background(), f.env("/repo"))
	if r.OK || !strings.Contains(r.Output, "something unexpected") || !strings.Contains(r.Output, "unrecognised") {
		t.Fatalf("an unrecognised line must fail the check with the line: %+v", r)
	}
}

// TestDeadcodeToolFailure: a non-zero exit (a build error) fails with the output.
func TestDeadcodeToolFailure(t *testing.T) {
	f := &fakeRunner{respond: func(string, []string) (string, int, error) { return "x.go:1: syntax error", 1, nil }}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": cc})), "deadcode").Run(context.Background(), f.env("/repo"))
	if r.OK || !strings.Contains(r.Output, "syntax error") {
		t.Fatalf("a deadcode run error must fail with its output: %+v", r)
	}
}

// nilawayRunner answers `go list -m` with the module path and the nilaway run
// with the given output and exit code.
func nilawayRunner(out string, code int) *fakeRunner {
	return &fakeRunner{respond: func(_ string, args []string) (string, int, error) {
		if len(args) > 0 && args[0] == "list" {
			return "example.com/mod\n", 0, nil
		}
		return out, code, nil
	}}
}

// TestNilawayCommand pins the pinned command: scoped to the unit's own module,
// with each exemption excluded as an import path under it, plain output.
func TestNilawayCommand(t *testing.T) {
	f := nilawayRunner("", 0)
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", NilawayVersion: testNilawayVersion,
		Exemptions: []PathExemption{{Path: "internal/legacy", Reason: "findings pending"}, {Path: "cmd/x/", Reason: "1 pending"}}}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"nilaway": cc})), "nilaway").Run(context.Background(), f.env("/repo"))
	if !r.OK {
		t.Fatalf("a clean run should pass: %+v", r)
	}
	if len(f.calls) != 2 || strings.Join(f.calls[0].args, " ") != "list -m" {
		t.Fatalf("want go list -m then the run, got %+v", f.calls)
	}
	want := "run go.uber.org/nilaway/cmd/nilaway@" + testNilawayVersion +
		" -pretty-print=false -include-pkgs=example.com/mod -exclude-pkgs=example.com/mod/internal/legacy,example.com/mod/cmd/x ./..."
	if got := strings.Join(f.calls[1].args, " "); f.calls[1].dir != "/repo/go" || got != want {
		t.Fatalf("command = %s %s\nwant %s", f.calls[1].dir, got, want)
	}
}

// TestNilawayFindings: findings fail a blocking check, and pass a report-only one
// with the findings surfaced as a report.
func TestNilawayFindings(t *testing.T) {
	out := "/repo/go/internal/store/migrate.go:137:15: error: Potential nil panic detected.\n"
	blocking := CheckConfig{Enabled: true, Tier: "pre-commit", NilawayVersion: testNilawayVersion}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"nilaway": blocking})), "nilaway").Run(context.Background(), nilawayRunner(out, 1).env("/repo"))
	if r.OK || !strings.Contains(r.Output, "migrate.go:137") {
		t.Fatalf("findings must fail a blocking nilaway: %+v", r)
	}
	report := blocking
	report.ReportOnly = true
	r = findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"nilaway": report})), "nilaway").Run(context.Background(), nilawayRunner(out, 1).env("/repo"))
	if !r.OK || !r.Report || !strings.Contains(r.Output, "migrate.go:137") {
		t.Fatalf("report-only nilaway must pass and report: %+v", r)
	}
}

// TestNilawayModuleLookupFailure: when the module path cannot be read the check
// fails rather than running unscoped.
func TestNilawayModuleLookupFailure(t *testing.T) {
	f := &fakeRunner{respond: func(string, []string) (string, int, error) { return "no go.mod", 1, nil }}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", NilawayVersion: testNilawayVersion}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"nilaway": cc})), "nilaway").Run(context.Background(), f.env("/repo"))
	if r.OK || len(f.calls) != 1 || !strings.Contains(r.Output, "no go.mod") {
		t.Fatalf("a failed module lookup must fail without running nilaway: %+v (calls %d)", r, len(f.calls))
	}
}

// TestDeadcodeFileExemption: an exemption path ending in .go names one file
// exactly; it does not exempt a sibling file or a path that merely starts with it.
func TestDeadcodeFileExemption(t *testing.T) {
	out := "internal/plan/planner.go:9:6: unreachable func: NewPlanner\n" +
		"internal/plan/planner_extra.go:3:6: unreachable func: X\n" +
		"internal/plan/orchestrator.go:7:6: unreachable func: Y\n"
	f := &fakeRunner{respond: func(string, []string) (string, int, error) { return out, 0, nil }}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion,
		Exemptions: []PathExemption{{Path: "internal/plan/planner.go", Reason: "unwired planner"}}}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": cc})), "deadcode").Run(context.Background(), f.env("/repo"))
	if r.OK || strings.Contains(r.Output, "planner.go:9") || !strings.Contains(r.Output, "planner_extra.go:3") ||
		!strings.Contains(r.Output, "orchestrator.go:7") || !strings.Contains(r.Output, "1 exempt") {
		t.Fatalf("a .go exemption must match exactly one file:\n%s", r.Output)
	}
}

// TestNilawayRejectsFileExemption: nilaway excludes whole packages, so a file
// exemption on it is a config error rather than a silent no-op.
func TestNilawayRejectsFileExemption(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "gate.yml")
	body := "stack: go\nunits:\n  - dir: go\nchecks:\n  nilaway: {enabled: true, tier: pre-commit, nilaway_version: v1, exemptions: [{path: internal/x/y.go, reason: r}]}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "package") {
		t.Fatalf("want a package-path error, got %v", err)
	}
}

// TestAnalysisRunnerErrors: an infrastructure failure to run either tool is a
// Result.Err, never a pass.
func TestAnalysisRunnerErrors(t *testing.T) {
	boom := errors.New("exec failed")
	dc := CheckConfig{Enabled: true, Tier: "pre-commit", DeadcodeVersion: testDeadcodeVersion}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"deadcode": dc})), "deadcode").Run(context.Background(), replying("", 0, boom).env("/repo"))
	if r.OK || !errors.Is(r.Err, boom) {
		t.Fatalf("deadcode runner error must surface: %+v", r)
	}
	f := &fakeRunner{respond: func(_ string, args []string) (string, int, error) {
		if len(args) > 0 && args[0] == "list" {
			return "example.com/mod\n", 0, nil
		}
		return "", 0, boom
	}}
	nc := CheckConfig{Enabled: true, Tier: "pre-commit", NilawayVersion: testNilawayVersion}
	r = findCheck(t, GoChecks(goCfg(map[string]CheckConfig{"nilaway": nc})), "nilaway").Run(context.Background(), f.env("/repo"))
	if r.OK || !errors.Is(r.Err, boom) {
		t.Fatalf("nilaway runner error must surface: %+v", r)
	}
}
