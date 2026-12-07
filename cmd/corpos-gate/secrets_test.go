package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// `corpos-gate secrets` runs the secrets check standalone
// (repos with no gate.yml) against a denylist that may live outside the repo,
// and --history scans every past commit.

func secretsRepo(t *testing.T) (repo, deny string) {
	t.Helper()
	requireGit(t)
	repo = t.TempDir()
	deny = filepath.Join(t.TempDir(), "pii-denylist")
	writeTestFile(t, deny, "# private terms\nacme-internal\n")
	runGit(t, repo, "init", "-q")
	writeTestFile(t, filepath.Join(repo, "a.txt"), "hello\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "init")
	return repo, deny
}

func runSecrets(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runCLI(append([]string{"secrets"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestSecretsCmd_StagedTermFails(t *testing.T) {
	repo, deny := secretsRepo(t)
	writeTestFile(t, filepath.Join(repo, "b.txt"), "built for acme-internal\n")
	runGit(t, repo, "add", "b.txt")
	code, out, _ := runSecrets("--root", repo, "--denylist", deny)
	if code != 1 || !strings.Contains(out, "acme-internal") {
		t.Fatalf("a staged denylisted term should fail: code=%d out=%s", code, out)
	}
}

func TestSecretsCmd_CleanStagePasses(t *testing.T) {
	repo, deny := secretsRepo(t)
	writeTestFile(t, filepath.Join(repo, "b.txt"), "fine\n")
	runGit(t, repo, "add", "b.txt")
	if code, out, errs := runSecrets("--root", repo, "--denylist", deny); code != 0 {
		t.Fatalf("a clean stage should pass: code=%d out=%s err=%s", code, out, errs)
	}
}

func TestSecretsCmd_DenylistFromEnv(t *testing.T) {
	repo, deny := secretsRepo(t)
	t.Setenv("CORPOS_GATE_PII_DENYLIST", deny)
	writeTestFile(t, filepath.Join(repo, "b.txt"), "acme-internal\n")
	runGit(t, repo, "add", "b.txt")
	if code, _, _ := runSecrets("--root", repo); code != 1 {
		t.Fatalf("CORPOS_GATE_PII_DENYLIST should supply the denylist: code=%d", code)
	}
}

func TestSecretsCmd_MissingDenylistWarns(t *testing.T) {
	repo, _ := secretsRepo(t)
	t.Setenv("CORPOS_GATE_PII_DENYLIST", "")
	code, _, errs := runSecrets("--root", repo, "--denylist", filepath.Join(t.TempDir(), "absent"))
	if code != 0 || !strings.Contains(errs, "absent") {
		t.Fatalf("a missing denylist should warn on stderr and check secrets only: code=%d err=%s", code, errs)
	}
}

func TestSecretsCmd_HistoryFindsPastCommit(t *testing.T) {
	repo, deny := secretsRepo(t)
	writeTestFile(t, filepath.Join(repo, "plan.md"), "rollout plan for acme-internal\n")
	runGit(t, repo, "add", "plan.md")
	runGit(t, repo, "commit", "-q", "-m", "add plan")
	runGit(t, repo, "rm", "-q", "plan.md")
	runGit(t, repo, "commit", "-q", "-m", "drop plan")
	// The term is gone from the tree, so the staged check passes ...
	if code, _, _ := runSecrets("--root", repo, "--denylist", deny); code != 0 {
		t.Fatalf("clean tree, nothing staged: want 0, got %d", code)
	}
	// ... but history still holds it.
	code, out, _ := runSecrets("--root", repo, "--denylist", deny, "--history")
	if code != 1 || !strings.Contains(out, "plan.md") || !strings.Contains(out, "acme-internal") {
		t.Fatalf("--history should report the past commit: code=%d out=%s", code, out)
	}
}

func TestSecretsCmd_HistoryClean(t *testing.T) {
	repo, deny := secretsRepo(t)
	if code, out, _ := runSecrets("--root", repo, "--denylist", deny, "--history"); code != 0 || !strings.Contains(out, "no secret") {
		t.Fatalf("clean history should pass: code=%d out=%s", code, out)
	}
}

func TestSecretsCmd_Errors(t *testing.T) {
	if code, _, _ := runSecrets("--bogus"); code != 2 {
		t.Errorf("a bad flag should exit 2, got %d", code)
	}
	t.Chdir(t.TempDir())
	if code, _, errs := runSecrets(); code != 2 || !strings.Contains(errs, "not inside a git repo") {
		t.Errorf("outside a repo should exit 2: code=%d err=%s", code, errs)
	}
	if code, _, _ := runSecrets("--root", t.TempDir(), "--history"); code != 2 {
		t.Errorf("git failing in a non-repo root should exit 2, got %d", code)
	}
}
