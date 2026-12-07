package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sophdn/corpos-gate/internal/langpolicy"
)

// goPrimaryPolicy is a minimal policy: Go is the only primary language and there
// is no carve-out, so any python file is a breach.
const goPrimaryPolicy = "schema_version = 1\n\n[[primary]]\nlanguage = \"go\"\n"

// runGit runs git in dir with a scrubbed, identity-pinned env, so the test does
// not read or write the developer's git config and `commit` works without one.
// requireGit fails the test when git is not on PATH (required: the gate runs
// in a git checkout).
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("git not on PATH (required: the gate runs in a git checkout)")
	}
}

// newPolicyRepo makes a temp git repo holding the go-primary policy, a main.go,
// and each further (name, body) file pair, all staged but not committed, and
// returns its dir.
func newPolicyRepo(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".language-policy.toml"), goPrimaryPolicy)
	writeTestFile(t, filepath.Join(dir, "main.go"), "package main\n")
	for i := 0; i+1 < len(files); i += 2 {
		writeTestFile(t, filepath.Join(dir, files[i]), files[i+1])
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "add", ".")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestLangpolicyAllScansWholeTree proves --all reports a committed breach that
// the default staged-diff mode does not see. This is the completion-check
// behavior: red while any second-language file remains, green once it is gone.
func TestLangpolicyAllScansWholeTree(t *testing.T) {
	requireGit(t)
	dir := newPolicyRepo(t, "tool.py", "print(1)\n")
	runGit(t, dir, "commit", "-q", "-m", "seed")

	// Default (staged) mode: the index matches HEAD, so nothing is in the diff.
	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--root", dir}, &out, &errb); code != 0 {
		t.Fatalf("staged mode exit = %d, want 0 (empty staged diff)\nstdout: %s\nstderr: %s",
			code, out.String(), errb.String())
	}

	// --all mode: the committed tool.py is a whole-tree breach.
	out.Reset()
	errb.Reset()
	if code := runCLI([]string{"langpolicy", "--all", "--root", dir}, &out, &errb); code != 1 {
		t.Fatalf("--all exit = %d, want 1 (a whole-tree python breach)\nstdout: %s\nstderr: %s",
			code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "tool.py") {
		t.Errorf("--all output does not name tool.py: %q", out.String())
	}
}

// TestLangpolicyAllCleanTree confirms --all passes when every tracked file is a
// primary-language or non-code file — the green end state of the completion check.
func TestLangpolicyAllCleanTree(t *testing.T) {
	requireGit(t)
	dir := newPolicyRepo(t, "README.md", "# hi\n")

	var out, errb bytes.Buffer
	if code := runCLI([]string{"langpolicy", "--all", "--root", dir}, &out, &errb); code != 0 {
		t.Fatalf("--all clean-tree exit = %d, want 0\nstdout: %s\nstderr: %s",
			code, out.String(), errb.String())
	}
}

// TestTrackedFilesAsAdded checks the ls-files parser skips blank lines and marks
// every path Added.
func TestTrackedFilesAsAdded(t *testing.T) {
	files := trackedFilesAsAdded("a.go\n\nb.py\n  c.txt  \n")
	if len(files) != 3 {
		t.Fatalf("got %d files, want 3: %+v", len(files), files)
	}
	for _, f := range files {
		if f.Status != langpolicy.Added {
			t.Fatalf("file %q status = %d, want Added", f.Path, f.Status)
		}
	}
	if files[2].Path != "c.txt" {
		t.Errorf("path not trimmed: %q", files[2].Path)
	}
}
