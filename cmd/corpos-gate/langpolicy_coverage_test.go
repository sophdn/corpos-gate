package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestLangpolicyFlagParseError proves an unknown flag on `langpolicy` is a
// usage error (exit 2), not a run against defaults.
func TestLangpolicyFlagParseError(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--nonexistent-flag"}, &out, &errb); code != 2 {
		t.Fatalf("langpolicy bad flag exit = %d, want 2", code)
	}
}

// TestLangpolicyDefaultRootFromGit proves that with no --root, cmdLangpolicy
// resolves the repo root from `git rev-parse --show-toplevel` of the cwd. The
// cwd is chdir'd into a real git repo with an empty staged diff, so the check
// resolves the root and passes.
func TestLangpolicyDefaultRootFromGit(t *testing.T) {
	requireGit(t)
	dir := newPolicyRepo(t)
	runGit(t, dir, "commit", "-q", "-m", "seed")

	// git toplevel comparison resolves symlinks (macOS /tmp), so chdir to the
	// resolved path to match what `git rev-parse --show-toplevel` reports.
	resolved, _ := filepath.EvalSymlinks(dir)
	t.Chdir(resolved)

	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy"}, &out, &errb); code != 0 {
		t.Fatalf("langpolicy default-root exit = %d, want 0\nstdout: %s\nstderr: %s", code, out.String(), errb.String())
	}
}

// TestLangpolicyDefaultRootNotGit proves cmdLangpolicy fails cleanly (exit 2)
// when no --root is given and the cwd is not inside a git repo.
func TestLangpolicyDefaultRootNotGit(t *testing.T) {
	requireGit(t)
	dir := t.TempDir() // not a git repo
	t.Chdir(dir)

	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy"}, &out, &errb); code != 2 {
		t.Fatalf("langpolicy in a non-git dir exit = %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "not inside a git repo") {
		t.Fatalf("stderr should explain the cwd is not a git repo: %q", errb.String())
	}
}

// TestLangpolicyPolicyAbsent proves a repo with no .language-policy.toml is a
// clean skip (exit 0), not a failure — the check is opt-in per repo.
func TestLangpolicyPolicyAbsent(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--root", dir}, &out, &errb); code != 0 {
		t.Fatalf("langpolicy without a policy file exit = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "absent — skipped") {
		t.Fatalf("stdout should note the policy is absent: %q", out.String())
	}
}

// TestLangpolicyMalformedPolicy proves a policy file that fails to parse or
// validate exits 1 with the parse error on stderr.
func TestLangpolicyMalformedPolicy(t *testing.T) {
	dir := t.TempDir()
	// schema_version 2 fails validate() — a well-formed TOML that the policy
	// parser rejects.
	writeTestFile(t, filepath.Join(dir, ".language-policy.toml"), "schema_version = 2\n\n[[primary]]\nlanguage = \"go\"\n")
	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--root", dir}, &out, &errb); code != 1 {
		t.Fatalf("langpolicy with a bad policy exit = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "schema_version") {
		t.Fatalf("stderr should carry the policy error: %q", errb.String())
	}
}

// TestLangpolicyAllGitFails proves `--all` exits 2 when `git ls-files` cannot
// run — here because --root points at a valid-policy directory that is not a
// git repo.
func TestLangpolicyAllGitFails(t *testing.T) {
	requireGit(t)
	dir := t.TempDir() // policy present, but not a git repo
	writeTestFile(t, filepath.Join(dir, ".language-policy.toml"), goPrimaryPolicy)
	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--all", "--root", dir}, &out, &errb); code != 2 {
		t.Fatalf("--all with failing git ls-files exit = %d, want 2\nstderr: %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "git ls-files failed") {
		t.Fatalf("stderr should name the failed git command: %q", errb.String())
	}
}

// TestLangpolicyStagedGitFails proves the default (staged) mode exits 2 when
// `git diff --cached` cannot run (non-git --root).
func TestLangpolicyStagedGitFails(t *testing.T) {
	requireGit(t)
	dir := t.TempDir() // policy present, not a git repo
	writeTestFile(t, filepath.Join(dir, ".language-policy.toml"), goPrimaryPolicy)
	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--root", dir}, &out, &errb); code != 2 {
		t.Fatalf("staged mode with failing git diff exit = %d, want 2\nstderr: %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "git diff failed") {
		t.Fatalf("stderr should name the failed git command: %q", errb.String())
	}
}

// TestLangpolicyAdvisoryVerdict proves an edit to a PRE-EXISTING second-language
// file is reported as advisory (a `~` line) and does NOT fail the check — the
// grandfather that spares a modified breach in the default staged-diff mode.
func TestLangpolicyAdvisoryVerdict(t *testing.T) {
	requireGit(t)
	dir := newPolicyRepo(t, "tool.py", "print(1)\n")
	runGit(t, dir, "commit", "-q", "-m", "seed")

	// Modify the pre-existing python file and stage it → git diff --cached
	// reports it as M (Modified), which checkOne grades as advisory.
	writeTestFile(t, filepath.Join(dir, "tool.py"), "print(2)\n")
	runGit(t, dir, "add", "tool.py")

	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--root", dir}, &out, &errb); code != 0 {
		t.Fatalf("advisory breach should NOT fail: exit = %d, want 0\nstdout: %s\nstderr: %s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "~ tool.py") {
		t.Fatalf("stdout should carry the advisory (~) line for tool.py: %q", out.String())
	}
}
