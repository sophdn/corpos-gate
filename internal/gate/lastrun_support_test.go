package gate

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The coverage check carries each missed floor as structured data, so the
// last-run summary can name the package and its margin without parsing text.
func TestCoverageShortfalls(t *testing.T) {
	// Aggregate breach: one (aggregate) shortfall.
	cfg := goCfg(map[string]CheckConfig{"coverage": {Enabled: true, Tier: "pre-push", Floor: 66}})
	f := &fakeRunner{respond: coverResponder("", "total:\t(statements)\t40.0%\n", 0, 0)}
	r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.env("/repo"))
	if want := []CoverageShortfall{{Package: AggregateCoverage, Percent: 40, Floor: 66}}; !reflect.DeepEqual(r.Shortfalls, want) {
		t.Fatalf("aggregate breach Shortfalls = %+v, want %+v", r.Shortfalls, want)
	}
	// Per-package breach masked by a passing aggregate: one package shortfall.
	profile := prof(
		[3]any{"m/internal/good/a.go", 990, 1},
		[3]any{"m/internal/bad/a.go", 5, 1},
		[3]any{"m/internal/bad/b.go", 5, 0},
	)
	cfg = goCfg(map[string]CheckConfig{"coverage": {Enabled: true, Tier: "pre-push", Floor: 95, PackageFloor: 95, Scope: "./..."}})
	f = &fakeRunner{respond: coverResponder(profile, "total:\t(statements)\t98.5%\n", 0, 0)}
	r = findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.env("/repo"))
	if want := []CoverageShortfall{{Package: "m/internal/bad", Percent: 50, Floor: 95}}; !reflect.DeepEqual(r.Shortfalls, want) {
		t.Fatalf("per-package Shortfalls = %+v, want %+v", r.Shortfalls, want)
	}
}

// A custom check that exits 0 and prints a GATE-SKIP: line is a SKIP with its
// reason and is marked NoCache; a non-zero exit or an indented marker is not.
func TestCustomCheckSkipMarker(t *testing.T) {
	cfg := &Config{Custom: []Custom{
		{Name: "skips", Cmd: "skip", Tier: "pre-commit"},
		{Name: "bare", Cmd: "bare", Tier: "pre-commit"},
		{Name: "failskip", Cmd: "failskip", Tier: "pre-commit"},
		{Name: "indented", Cmd: "indented", Tier: "pre-commit"},
	}}
	checks := CustomChecks(cfg)
	f := &fakeRunner{respond: func(_ string, args []string) (string, int, error) {
		switch args[1] {
		case "skip":
			return "checking\nGATE-SKIP: node_modules missing\r\n", 0, nil
		case "bare":
			return "GATE-SKIP:", 0, nil
		case "failskip":
			return "GATE-SKIP: nope", 1, nil
		default:
			return "  GATE-SKIP: not at line start", 0, nil
		}
	}}
	run := func(name string) Result { return findCheck(t, checks, name).Run(context.Background(), f.env("/repo")) }
	if r := run("skips"); !r.Skipped || !r.OK || !r.NoCache || r.Output != "node_modules missing" {
		t.Fatalf("marker line should skip with its reason: %+v", r)
	}
	if r := run("bare"); !r.Skipped || r.Output != "skipped (no reason given)" {
		t.Fatalf("bare marker should skip with a stock reason: %+v", r)
	}
	if r := run("failskip"); r.OK || r.Skipped {
		t.Fatalf("a non-zero exit fails even with the marker: %+v", r)
	}
	if r := run("indented"); !r.OK || r.Skipped || r.NoCache {
		t.Fatalf("an indented marker is ordinary output, a PASS: %+v", r)
	}
}

// Run names the reason of a skipped check on its own line.
func TestRunPrintsSkipReason(t *testing.T) {
	cfg := &Config{Custom: []Custom{{Name: "skips", Cmd: "skip", Tier: "pre-commit"}}}
	f := &fakeRunner{respond: func(string, []string) (string, int, error) { return "GATE-SKIP: tool absent", 0, nil }}
	var out bytes.Buffer
	env := f.env("/repo")
	env.Out = &out
	if _, ok, err := Run(context.Background(), cfg, TierPreCommit, env, nil); !ok || err != nil {
		t.Fatalf("a skip is not a failure: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(out.String(), "skips ... SKIP") || !strings.Contains(out.String(), "skipped: tool absent") {
		t.Fatalf("the skip and its reason should be printed:\n%s", out.String())
	}
}

// loadCustom loads a shell-stack gate.yml whose custom: block is body.
func loadCustom(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gate.yml")
	if err := os.WriteFile(p, []byte("stack: shell\nunits:\n  - dir: x\ncustom:\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// A custom check declares the env vars its verdict depends on, and EnvInputs
// returns their sorted union so the verdict key can cover them.
func TestCustomEnvInputs(t *testing.T) {
	cfg, err := loadCustom(t, `  - { name: a, cmd: "true", tier: pre-commit, env: [SIBLING_DIR, B_VAR] }
  - { name: b, cmd: "true", tier: pre-commit, env: [B_VAR] }
  - { name: c, cmd: "true", tier: pre-commit }
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.EnvInputs(); !reflect.DeepEqual(got, []string{"B_VAR", "SIBLING_DIR"}) {
		t.Fatalf("EnvInputs = %q", got)
	}
	// No declared env: an empty, non-nil list.
	cfg, err = loadCustom(t, "  - { name: c, cmd: \"true\", tier: pre-commit }\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.EnvInputs(); got == nil || len(got) != 0 {
		t.Fatalf("EnvInputs with none declared = %#v", got)
	}
}

// An env entry must be a plain variable name, so a typo such as `DIR=x` or an
// empty entry fails at load instead of silently keying on a variable that
// never exists.
func TestCustomEnvRejectsBadNames(t *testing.T) {
	for _, name := range []string{`""`, `"A=B"`, `"1ABC"`, `"has space"`, `"a-b"`} {
		_, err := loadCustom(t, "  - { name: c, cmd: \"true\", tier: pre-commit, env: ["+name+"] }\n")
		if err == nil || !strings.Contains(err.Error(), "env") {
			t.Errorf("env %s: want an env error, got %v", name, err)
		}
	}
}
