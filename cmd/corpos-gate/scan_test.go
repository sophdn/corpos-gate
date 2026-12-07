package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
	"github.com/sophdn/corpos-gate/internal/scan"
)

// fakeScanDeps answers git with one tracked shell file and jscpd with the
// pinned version and an empty report, so the scan writes a real report
// without touching the host.
func fakeScanDeps(t *testing.T) func() scan.Deps {
	t.Helper()
	return func() scan.Deps {
		return scan.Deps{
			Run: func(_ context.Context, _, name string, args ...string) (string, int, error) {
				cmd := name + " " + strings.Join(args, " ")
				switch {
				case cmd == "git ls-files":
					return "run.sh\n", 0, nil
				case strings.HasPrefix(cmd, "git log"):
					return "run.sh\nrun.sh\n", 0, nil
				case cmd == "jscpd --version":
					return "jscpd 5.3.2\n", 0, nil
				}
				return "", 0, nil
			},
			ReadFile:   func(string) ([]byte, error) { return []byte(`{"duplicates":[]}`), nil },
			LoadConfig: gate.Load,
			Now:        func() time.Time { return time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC) },
		}
	}
}

func writeScanRepo(t *testing.T, scanBlock string) string {
	t.Helper()
	dir := t.TempDir()
	body := "stack: shell\nunits:\n  - dir: .\n" + scanBlock
	if err := os.WriteFile(filepath.Join(dir, "gate.yml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write gate.yml: %v", err)
	}
	return dir
}

func withScanDeps(t *testing.T) {
	t.Helper()
	orig := scanDeps
	scanDeps = fakeScanDeps(t)
	t.Cleanup(func() { scanDeps = orig })
}

func TestScanWritesBothReports(t *testing.T) {
	withScanDeps(t)
	repo := writeScanRepo(t, "scan:\n  jscpd_version: 5.3.2\n  top: 7\n")
	out := filepath.Join(t.TempDir(), "report")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"scan", "--config", filepath.Join(repo, "gate.yml"), "--out", out}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "0 findings") || !strings.Contains(stdout.String(), filepath.Join(out, "scan-report.md")) {
		t.Fatalf("stdout = %q", stdout.String())
	}
	md, err := os.ReadFile(filepath.Join(out, "scan-report.md"))
	if err != nil {
		t.Fatalf("markdown report: %v", err)
	}
	if !strings.Contains(string(md), "The tables show the top 7.") || !strings.Contains(string(md), "/run.sh | 2 | 1 | 2 |") {
		t.Fatalf("markdown = %s", md)
	}
	if _, err := os.Stat(filepath.Join(out, "scan-report.json")); err != nil {
		t.Fatalf("json report: %v", err)
	}
}

func TestScanDefaultsTheOutputDirToTheRepo(t *testing.T) {
	withScanDeps(t)
	repo := writeScanRepo(t, "scan:\n  jscpd_version: 5.3.2\n")
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"scan", "--config", filepath.Join(repo, "gate.yml")}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "scan-report", "scan-report.md")); err != nil {
		t.Fatalf("default report dir: %v", err)
	}
}

func TestScanFailsWithoutAJscpdPin(t *testing.T) {
	withScanDeps(t)
	repo := writeScanRepo(t, "")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"scan", "--config", filepath.Join(repo, "gate.yml"), "--out", t.TempDir()}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "jscpd_version") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}

func TestScanBadFlagAndMissingConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"scan", "--nope"}, &stdout, &stderr); code != 2 {
		t.Fatalf("bad flag exit %d", code)
	}
	if code := runCLI([]string{"scan", "--config", filepath.Join(t.TempDir(), "missing.yml")}, &stdout, &stderr); code != 1 {
		t.Fatalf("missing config exit %d", code)
	}
}

func TestScanUnwritableOutput(t *testing.T) {
	withScanDeps(t)
	repo := writeScanRepo(t, "scan:\n  jscpd_version: 5.3.2\n")
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"scan", "--config", filepath.Join(repo, "gate.yml"), "--out", filepath.Join(blocker, "sub")}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1 when the output dir cannot be made", code)
	}
}

func TestScanRepos(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got, err := scanRepos("", []string{".", "../beta"}, "/dev/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if want := []scan.Repo{{Name: "alpha", Path: "/dev/alpha"}, {Name: "beta", Path: "/dev/beta"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("configured repos = %+v", got)
	}
	got, err = scanRepos("a, /abs/b ,", nil, "/dev/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if want := []scan.Repo{{Name: "a", Path: filepath.Join(wd, "a")}, {Name: "b", Path: "/abs/b"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("flag repos = %+v", got)
	}
	got, err = scanRepos("", nil, "/dev/alpha")
	if err != nil || len(got) != 1 || got[0].Path != "/dev/alpha" {
		t.Errorf("default repos = %+v, %v", got, err)
	}
	if _, err := scanRepos("", []string{"x/alpha", "y/alpha"}, "/dev"); err == nil || !strings.Contains(err.Error(), "share the name") {
		t.Errorf("want a duplicate-name error, got %v", err)
	}
}

// A linked worktree is named after its main checkout, so gate.yml's
// scan.ignore patterns ("app/...") match when the scan runs from a
// worktree such as app-wt-<branch>.
func TestScanReposNamesAWorktreeAfterItsMainCheckout(t *testing.T) {
	dev := t.TempDir()
	wt := filepath.Join(dev, "alpha-wt-feature")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	gitFile := "gitdir: " + filepath.Join(dev, "alpha", ".git", "worktrees", "alpha-wt-feature") + "\n"
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte(gitFile), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := scanRepos("", []string{".", "../beta"}, wt)
	if err != nil {
		t.Fatal(err)
	}
	if want := []scan.Repo{{Name: "alpha", Path: wt}, {Name: "beta", Path: filepath.Join(dev, "beta")}}; !reflect.DeepEqual(got, want) {
		t.Errorf("worktree repos = %+v", got)
	}
}

func TestFirstPositive(t *testing.T) {
	if got := firstPositive(0, -1, 7, 9); got != 7 {
		t.Fatalf("firstPositive = %d", got)
	}
	if got := firstPositive(0); got != 0 {
		t.Fatalf("firstPositive(0) = %d", got)
	}
}

// TestScanDefaultDepsAreWired: the production deps carry every side effect.
func TestScanDefaultDepsAreWired(t *testing.T) {
	d := scanDeps()
	if d.Run == nil || d.ReadFile == nil || d.LoadConfig == nil || d.Now == nil {
		t.Fatalf("default scan deps has a nil field: %+v", d)
	}
}

// TestScanFailureExits covers each way the scan stops before a report lands:
// a repo list with clashing names, no temp dir, and a report file that
// cannot be written.
func TestScanFailureExits(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, repo string) []string
		want  string
	}{
		{
			// Two --repos entries named alike cannot be told apart in the report.
			name: "clashing repo names",
			setup: func(_ *testing.T, _ string) []string {
				return []string{"--repos", "a/same,b/same"}
			},
			want: "share the name",
		},
		{
			// The scratch dir for jscpd's output cannot be made.
			name: "no temp dir",
			setup: func(t *testing.T, _ string) []string {
				t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
				return nil
			},
			want: "corpos-gate scan:",
		},
		{
			// The output dir exists, but a directory sits where the report goes.
			name: "report not writable",
			setup: func(t *testing.T, _ string) []string {
				out := t.TempDir()
				if err := os.Mkdir(filepath.Join(out, "scan-report.json"), 0o755); err != nil {
					t.Fatal(err)
				}
				return []string{"--out", out}
			},
			want: "scan-report.json",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withScanDeps(t)
			repo := writeScanRepo(t, "scan:\n  jscpd_version: 5.3.2\n")
			args := append([]string{"scan", "--config", filepath.Join(repo, "gate.yml")}, tc.setup(t, repo)...)
			var stdout, stderr bytes.Buffer
			if code := runCLI(args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit %d, stderr %q, want exit 1 naming %q", code, stderr.String(), tc.want)
			}
		})
	}
}

// TestRepoNameKeepsADirNameForANonWorktreeGitFile: a .git file that points
// somewhere other than <main>/.git/worktrees (a submodule, say) leaves the
// repo named after its own directory.
func TestRepoNameKeepsADirNameForANonWorktreeGitFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "child")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: ../parent/.git/modules/child\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := repoName(dir); got != "child" {
		t.Fatalf("repoName = %q, want child", got)
	}
}
