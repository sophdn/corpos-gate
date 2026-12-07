package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A denylist can live OUTSIDE the repo (absolute or ~/
// path), so a public repo can be checked against private terms without
// committing them; and HistorySecrets scans every past commit.

// writeDeny writes a denylist holding the one test term, acme-internal.
func writeDeny(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("acme-internal\n"), 0o644); err != nil {
		t.Fatalf("write denylist: %v", err)
	}
	return p
}

func TestSecretsAbsoluteDenylistOutsideRepo(t *testing.T) {
	outside := writeDeny(t, t.TempDir(), "private-deny")
	f := replying("+see acme-internal docs\n", 0, nil)
	r := secretsCheck(t, CheckConfig{Enabled: true, Tier: "pre-commit", Denylist: outside}).Run(context.Background(), f.env(t.TempDir()))
	if r.OK || !strings.Contains(r.Output, "acme-internal") {
		t.Fatalf("an out-of-tree denylist should be honored: %+v", r)
	}
	// An out-of-tree path is not a pathspec git can exclude; passing one makes
	// git fail with "outside repository".
	for _, a := range f.calls[0].args {
		if strings.Contains(a, outside) {
			t.Fatalf("an out-of-tree denylist must not become a pathspec: %v", f.calls[0].args)
		}
	}
	if strings.Contains(r.Output, outside) {
		t.Errorf("the report must not print the private denylist path: %s", r.Output)
	}
}

func TestResolveDenylist_NoHomeFallsBackToRepo(t *testing.T) {
	t.Setenv("HOME", "")
	if abs, rel := resolveDenylist("/repo", "~/deny"); abs != "/repo/~/deny" || rel != "~/deny" {
		t.Errorf("with no HOME a ~/ path stays repo-relative: (%q, %q)", abs, rel)
	}
}

func TestSecretsTildeDenylist(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeDeny(t, home, "deny")
	f := replying("+acme-internal\n", 0, nil)
	r := secretsCheck(t, CheckConfig{Enabled: true, Tier: "pre-commit", Denylist: "~/deny"}).Run(context.Background(), f.env(t.TempDir()))
	if r.OK {
		t.Fatalf("a ~/ denylist should resolve under HOME: %+v", r)
	}
}

func TestResolveDenylist(t *testing.T) {
	t.Setenv("HOME", "/h")
	cases := []struct{ in, abs, rel string }{
		{"", "/repo/.pii-denylist", ".pii-denylist"},
		{"custom.txt", "/repo/custom.txt", "custom.txt"},
		{"/etc/deny", "/etc/deny", ""},
		{"~/deny", "/h/deny", ""},
	}
	for _, c := range cases {
		abs, rel := resolveDenylist("/repo", c.in)
		if abs != c.abs || rel != c.rel {
			t.Errorf("resolveDenylist(%q) = (%q, %q), want (%q, %q)", c.in, abs, rel, c.abs, c.rel)
		}
	}
}

// historyLog is a `git log --all -p -U0 --format=<historyFormat>` reply: two
// commits, one with a denylisted term in its message, one adding a denylisted
// line, a waived line, and the in-repo denylist file itself.
const historyLog = historyCommitMarker + "1111111111111111111111111111111111111111\n" +
	"add router\n" +
	"\n" +
	"diff --git a/router.go b/router.go\n" +
	"+++ b/router.go\n" +
	"@@ -0,0 +1,2 @@\n" +
	"+// ported from acme-internal\n" +
	"+// acme-internal again pii-allow\n" +
	"diff --git a/.pii-denylist b/.pii-denylist\n" +
	"+++ b/.pii-denylist\n" +
	"+acme-internal\n" +
	historyCommitMarker + "2222222222222222222222222222222222222222\n" +
	"plan for acme-internal rollout\n" +
	"diff --git a/a.txt b/a.txt\n" +
	"+++ b/a.txt\n" +
	"+clean\n" +
	"-acme-internal removed\n"

func TestHistorySecretsReportsEveryCommit(t *testing.T) {
	dir := t.TempDir()
	writeDeny(t, dir, ".pii-denylist")
	f := replying(historyLog, 0, nil)
	r := HistorySecrets(context.Background(), f.env(dir), "")
	if r.OK {
		t.Fatalf("history with a denylisted term should fail: %+v", r)
	}
	if !containsArg(f.calls[0].args, "--all") || !containsArg(f.calls[0].args, "-p") {
		t.Errorf("history must scan every ref with patches: %v", f.calls[0].args)
	}
	for _, want := range []string{"111111111111 router.go", "222222222222 commit message"} {
		if !strings.Contains(r.Output, want) {
			t.Errorf("report should contain %q:\n%s", want, r.Output)
		}
	}
	for _, not := range []string{".pii-denylist:", "again", "removed"} {
		if strings.Contains(r.Output, not) {
			t.Errorf("report should not contain %q (denylist file, waiver, removed line):\n%s", not, r.Output)
		}
	}
	if !strings.Contains(r.Output, "2 hit(s)") {
		t.Errorf("report should count hits:\n%s", r.Output)
	}
}

func TestHistorySecretsSecretPattern(t *testing.T) {
	log := historyCommitMarker + "3333333333333333333333333333333333333333\nmsg\ndiff --git a/k b/k\n+++ b/k\n+AKIA" + strings.Repeat("B", 16) + "\n"
	r := HistorySecrets(context.Background(), replying(log, 0, nil).env(t.TempDir()), "")
	if r.OK || !strings.Contains(r.Output, "aws-access-key-id") {
		t.Fatalf("a secret in history should fail: %+v", r)
	}
}

func TestHistorySecretsClean(t *testing.T) {
	r := HistorySecrets(context.Background(), replying(historyCommitMarker+"4444\nfine\n", 0, nil).env(t.TempDir()), "")
	if !r.OK {
		t.Fatalf("clean history should pass: %+v", r)
	}
}

func TestHistorySecretsCapsReport(t *testing.T) {
	var b strings.Builder
	b.WriteString(historyCommitMarker + "5555555555555555\nm\ndiff --git a/f b/f\n+++ b/f\n")
	for i := 0; i < maxHistoryHits+10; i++ {
		b.WriteString("+acme-internal\n")
	}
	dir := t.TempDir()
	deny := writeDeny(t, dir, "d")
	r := HistorySecrets(context.Background(), replying(b.String(), 0, nil).env(dir), deny)
	if r.OK || !strings.Contains(r.Output, "and 10 more") {
		t.Fatalf("report should cap and count the rest: %s", r.Output)
	}
}

func TestHistorySecretsGitFaults(t *testing.T) {
	if r := HistorySecrets(context.Background(), replying("", -1, errors.New("no git")).env("/r"), ""); r.Err == nil {
		t.Errorf("an exec error should surface as Err: %+v", r)
	}
	if r := HistorySecrets(context.Background(), replying("fatal: no commits", 128, nil).env("/r"), ""); r.OK || !strings.Contains(r.Output, "git log failed") {
		t.Errorf("a non-zero git log should fail clearly: %+v", r)
	}
}

func TestStagedSecretsUsesDenylist(t *testing.T) {
	deny := writeDeny(t, t.TempDir(), "d")
	r := StagedSecrets(context.Background(), replying("+acme-internal\n", 0, nil).env(t.TempDir()), deny)
	if r.OK || r.Name != "secrets" {
		t.Fatalf("StagedSecrets should run the secrets check with the denylist: %+v", r)
	}
}
