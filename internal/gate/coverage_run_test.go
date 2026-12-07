package gate

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
)

// coverTotalResponder answers `go tool cover` with an 80% total and every
// other command with success.
func coverTotalResponder(_ string, args []string) (string, int, error) {
	if len(args) > 0 && args[0] == "tool" {
		return "total:\t(statements)\t80.0%\n", 0, nil
	}
	return "", 0, nil
}

// test_timeout reaches the coverage run as `go test -timeout=<v>`, and is
// absent when unset so go test's own default applies.
func TestCoverageTestTimeout(t *testing.T) {
	cfg := goCfg(map[string]CheckConfig{"coverage": {Enabled: true, Tier: "pre-push", Floor: 66, Scope: "./...", TestTimeout: "30m"}})
	f := &fakeRunner{respond: coverTotalResponder}
	findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.prePushEnv())
	if !containsArg(f.calls[0].args, "-timeout=30m") {
		t.Fatalf("coverage with test_timeout=30m should pass -timeout=30m: %+v", f.calls[0].args)
	}
	cfgNone := goCfg(map[string]CheckConfig{"coverage": {Enabled: true, Tier: "pre-push", Floor: 66, Scope: "./..."}})
	fNone := &fakeRunner{respond: coverTotalResponder}
	findCheck(t, GoChecks(cfgNone), "coverage").Run(context.Background(), fNone.prePushEnv())
	for _, a := range fNone.calls[0].args {
		if strings.HasPrefix(a, "-timeout") {
			t.Fatalf("coverage with test_timeout unset should not pass -timeout: %+v", fNone.calls[0].args)
		}
	}
}

// A `panic: test timed out` run is reported as a timeout naming the package,
// not as "a test failed".
func TestCoverageTimeoutIsNamedAsATimeout(t *testing.T) {
	out := strings.Join([]string{
		"panic: test timed out after 10m0s",
		"\trunning tests:",
		"\t\tTestSlow (2s)",
		"FAIL\tm/internal/work\t600.123s",
		"FAIL\tm/internal/work\t600.123s",
		"ok  \tm/internal/other\t0.045s",
		"",
	}, "\n")
	cfg := goCfg(map[string]CheckConfig{"coverage": {Enabled: true, Tier: "pre-push", Floor: 66, Scope: "./..."}})
	f := &fakeRunner{respond: func(_ string, args []string) (string, int, error) {
		if len(args) > 0 && args[0] == "test" {
			return out, 1, nil
		}
		return "", 0, nil
	}}
	r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.prePushEnv())
	if r.OK {
		t.Fatalf("a timed-out run must fail the coverage check: %+v", r)
	}
	heading, _, _ := strings.Cut(r.Output, "\n")
	if !strings.Contains(heading, "TIMED OUT after 10m0s") || !strings.HasSuffix(heading, "packages: m/internal/work:") {
		t.Errorf("heading should name the timeout and the package once, got %q", heading)
	}
	if strings.Contains(heading, "a test failed") {
		t.Errorf("a timeout must not read as a test failure: %q", heading)
	}
}

// coverageTestFailHeading: a plain failure says a test failed; a timeout with
// no FAIL summary line names the timeout alone.
func TestCoverageTestFailHeading(t *testing.T) {
	cases := []struct {
		name, out, want string
	}{
		// an assertion failure: the test, not the floor.
		{"test failed", "--- FAIL: TestX (0.01s)\nFAIL\tm/a\t0.1s\n", "coverage test run failed (a test failed, not the coverage floor)"},
		// a timeout whose package line is missing still names the timeout.
		{"timeout only", "panic: test timed out after 5s\n", "coverage test run TIMED OUT after 5s (no assertion failed; raise test_timeout or rerun with less load)"},
		// the [build failed] suffix is trimmed from the package.
		{"timeout build-failed form", "panic: test timed out after 1m0s\nFAIL\tm/b [build failed]\n", "coverage test run TIMED OUT after 1m0s (no assertion failed; raise test_timeout or rerun with less load): packages: m/b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := coverageTestFailHeading(c.out); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// test_env reaches the coverage run's environment with {root} expanded, is
// not set for the cover tool afterwards, and leaves a value the caller already
// exported alone (so a direct gate run and a wrapper that exports it give the
// go test cache the same key).
func TestCoverageTestEnv(t *testing.T) {
	const name = "CORPOS_GATE_TEST_ENV_PROBE"
	seen := map[string]string{}
	resp := func(_ string, args []string) (string, int, error) {
		seen[args[0]] = os.Getenv(name)
		if args[0] == "tool" {
			return "total:\t(statements)\t80.0%\n", 0, nil
		}
		return "", 0, nil
	}
	cfg := goCfg(map[string]CheckConfig{"coverage": {Enabled: true, Tier: "pre-push", Floor: 66, Scope: "./...",
		TestEnv: map[string]string{name: "{root}/vendor/lib.so"}}})
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{respond: resp}
	if r := findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), f.prePushEnv()); !r.OK {
		t.Fatalf("coverage: %+v", r)
	}
	if seen["test"] != "/repo/vendor/lib.so" || seen["tool"] != "" {
		t.Errorf("test saw %q, cover tool saw %q; want /repo/vendor/lib.so and unset", seen["test"], seen["tool"])
	}
	if _, ok := os.LookupEnv(name); ok {
		t.Error("test_env must be unset after the run")
	}
	t.Setenv(name, "/exported/by/wrapper.so")
	findCheck(t, GoChecks(cfg), "coverage").Run(context.Background(), (&fakeRunner{respond: resp}).prePushEnv())
	if seen["test"] != "/exported/by/wrapper.so" || os.Getenv(name) != "/exported/by/wrapper.so" {
		t.Errorf("an exported value must win and survive: test saw %q", seen["test"])
	}
}

// validateCoverageRun accepts a Go duration and variable names, and rejects
// the rest, plus a reasonless package-floor exemption.
func TestValidateCoverageRunKeys(t *testing.T) {
	cases := []struct {
		name    string
		cc      CheckConfig
		wantErr string
	}{
		// a positive duration is valid.
		{"timeout ok", CheckConfig{Tier: "pre-push", TestTimeout: "30m"}, ""},
		// prose is not a duration.
		{"timeout prose", CheckConfig{Tier: "pre-push", TestTimeout: "half an hour"}, "not a positive Go duration"},
		// zero would make every package time out at once.
		{"timeout zero", CheckConfig{Tier: "pre-push", TestTimeout: "0s"}, "not a positive Go duration"},
		// a POSIX name is valid.
		{"env ok", CheckConfig{Tier: "pre-push", TestEnv: map[string]string{"LIB_PATH": "{root}/x"}}, ""},
		// a space is not a variable name.
		{"env bad name", CheckConfig{Tier: "pre-push", TestEnv: map[string]string{"NOT A NAME": "x"}}, "is not a variable name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateCheck("go", "coverage", c.cc)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("want valid, got %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("want error containing %q, got %v", c.wantErr, err)
			}
		})
	}
}

// A check's test_env names join the verdict key's env inputs, merged with the
// custom checks' declared env and de-duplicated.
func TestEnvInputsIncludeTestEnv(t *testing.T) {
	cfg := &Config{
		Custom: []Custom{{Name: "c", Cmd: "true", Tier: "pre-commit", Env: []string{"SIBLING_DIR", "B_VAR"}}},
		Checks: map[string]CheckConfig{"coverage": {TestEnv: map[string]string{"LIB_PATH": "x", "B_VAR": "y"}}},
	}
	if got := cfg.EnvInputs(); !reflect.DeepEqual(got, []string{"B_VAR", "LIB_PATH", "SIBLING_DIR"}) {
		t.Fatalf("EnvInputs = %q", got)
	}
}

// parseProfileLine skips everything that is not a well-formed block line.
func TestParseProfileLine(t *testing.T) {
	cases := []struct {
		name, line, pkg string
		ok              bool
	}{
		// a block line yields its package directory.
		{"block", "m/internal/a/x.go:1.1,2.2 3 1", "m/internal/a", true},
		// the mode header is not a block.
		{"mode", "mode: set", "", false},
		// too few fields.
		{"short", "m/internal/a/x.go:1.1,2.2 3", "", false},
		// a non-numeric statement count.
		{"bad stmt", "m/internal/a/x.go:1.1,2.2 x 1", "", false},
		// a non-numeric hit count.
		{"bad count", "m/internal/a/x.go:1.1,2.2 3 y", "", false},
		// a file with no package directory.
		{"no dir", "x.go:1.1,2.2 3 1", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pkg, _, _, ok := parseProfileLine(c.line)
			if ok != c.ok || pkg != c.pkg {
				t.Errorf("parseProfileLine(%q) = %q, %v; want %q, %v", c.line, pkg, ok, c.pkg, c.ok)
			}
		})
	}
}

// unitPrefix maps a root unit to no prefix and a subdirectory unit to "dir/".
func TestUnitPrefix(t *testing.T) {
	for dir, want := range map[string]string{".": "", "": "", "go": "go/", "go/": "go/"} {
		if got := unitPrefix(Unit{Dir: dir}); got != want {
			t.Errorf("unitPrefix(%q) = %q, want %q", dir, got, want)
		}
	}
}

// A runner error while resolving the changed-package scope fails the coverage
// check as an infrastructure error, whichever git or go list call it hits.
func TestCoverageChangedScope_RunnerErrors(t *testing.T) {
	boom := os.ErrPermission
	for _, failOn := range []string{"git", "list -e", "list -f"} {
		t.Run(failOn, func(t *testing.T) {
			ok := changedScopeRunner("go/internal/foo/a.go\n", "m/internal/foo\n", "m/internal/foo\t\n", "total:\t(statements)\t96.0%\n")
			f := &fakeRunner{respond: func(name string, args []string) (string, int, error) {
				call := name
				if name == "go" && args[0] == "list" {
					call = "list -f"
					if containsArg(args, "-e") {
						call = "list -e"
					}
				}
				if call == failOn {
					return "", 1, boom
				}
				return ok(name, args)
			}}
			r := findCheck(t, GoChecks(changedScopeCoverageCfg()), "coverage").Run(context.Background(), f.env("/repo"))
			if r.Err == nil {
				t.Fatalf("a %s failure must surface as an error: %+v", failOn, r)
			}
		})
	}
}
