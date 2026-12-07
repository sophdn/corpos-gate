package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// coverageRepo builds a throwaway git repo holding a one-package Go module and
// a gate.yml with a 95% per-package floor, with one fully covered function
// committed on main. The module is the repo root (unit dir "."), so this also
// exercises the no-prefix path mapping.
func coverageRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("go.mod", "module demo\n\ngo 1.26\n")
	write("gate.yml", "stack: go\nunits:\n  - dir: .\nchecks:\n  coverage: { enabled: true, tier: pre-commit, floor: 95, package_floor: 95 }\n")
	write("p/p.go", "package p\n\n// A doubles x.\nfunc A(x int) int {\n\treturn x * 2\n}\n")
	write("p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A(2) != 4 {\n\t\tt.Fatal(\"A\")\n\t}\n}\n")
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "init")
	git("checkout", "-q", "-b", "work")
	return dir
}

func TestCoverageSubcommand(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	dir := coverageRepo(t)
	cfg := filepath.Join(dir, "gate.yml")

	// Nothing changed vs main yet: a note, and a pass.
	var out, errb bytes.Buffer
	if code := runCLI([]string{"coverage", "--config", cfg}, &out, &errb); code != 0 {
		t.Fatalf("clean tree exit = %d\n%s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "no changed Go package") {
		t.Fatalf("clean tree output:\n%s", out.String())
	}

	// An untested function on the branch drops p below 95 and is listed.
	body := "package p\n\n// A doubles x.\nfunc A(x int) int {\n\treturn x * 2\n}\n\n// B triples x.\nfunc B(x int) int {\n\treturn x * 3\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "p", "p.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	code := runCLI([]string{"coverage", "--config", cfg, "--base", "main"}, &out, &errb)
	if code != 1 {
		t.Fatalf("below-floor exit = %d, want 1\n%s%s", code, out.String(), errb.String())
	}
	for _, want := range []string{"50.00%", "+1", "demo/p", "p/p.go:9-11  (1 stmt)", "FAIL"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestCoverageSubcommandErrors(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runCLI([]string{"coverage", "--nope"}, &out, &errb); code != 2 {
		t.Fatalf("bad flag exit = %d", code)
	}
	if code := runCLI([]string{"coverage", "extra"}, &out, &errb); code != 2 {
		t.Fatalf("extra arg exit = %d", code)
	}
	if code := runCLI([]string{"coverage", "--config", filepath.Join(t.TempDir(), "nope.yml")}, &out, &errb); code != 1 {
		t.Fatalf("missing config exit = %d", code)
	}
	// A config outside any git repo: merge-base fails.
	dir := t.TempDir()
	cfg := filepath.Join(dir, "gate.yml")
	if err := os.WriteFile(cfg, []byte("stack: go\nunits:\n  - dir: .\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	errb.Reset()
	if code := runCLI([]string{"coverage", "--config", cfg}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "corpos-gate coverage:") {
		t.Fatalf("no repo exit = %d stderr=%s", code, errb.String())
	}
}
