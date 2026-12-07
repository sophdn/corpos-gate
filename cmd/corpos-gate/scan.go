package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
	"github.com/sophdn/corpos-gate/internal/scan"
)

// scanDeps builds the scan's side effects. Tests replace it with fakes.
var scanDeps = func() scan.Deps {
	return scan.Deps{Run: gate.OSRunner, ReadFile: os.ReadFile, LoadConfig: gate.Load, Now: time.Now}
}

// cmdScan handles `corpos-gate scan`: the on-demand optimization report. It
// is not a gate tier. It exits 0 when the report is written, whatever it
// found, and 1 when the scan could not run.
func cmdScan(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to gate.yml (default: found by walking up / git root)")
	reposStr := fs.String("repos", "", "comma-separated repo paths (default: scan.repos in gate.yml, else this repo)")
	outDir := fs.String("out", "", "directory for scan-report.json and scan-report.md (default: <repo>/scan-report)")
	top := fs.Int("top", 0, "findings and hotspots to keep (default: scan.top in gate.yml, else 50)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, root, _, code := loadForCmd(*configPath, "pre-commit", stderr)
	if cfg == nil {
		return code
	}
	sc := gate.ScanConfig{}
	if cfg.Scan != nil {
		sc = *cfg.Scan
	}
	repos, err := scanRepos(*reposStr, sc.Repos, root)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate scan: %v\n", err)
		return 1
	}
	opts := scan.Options{
		Repos:           repos,
		Top:             firstPositive(*top, sc.Top, scan.DefaultTop),
		ChurnMonths:     firstPositive(sc.ChurnMonths, scan.DefaultChurnMonths),
		JscpdVersion:    sc.JscpdVersion,
		GocognitVersion: sc.GocognitVersion,
		Ignore:          sc.Ignore,
	}
	work, err := os.MkdirTemp("", "corpos-gate-scan-*")
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate scan: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(work) }()
	opts.WorkDir = work

	rep, err := scan.Run(context.Background(), scanDeps(), opts)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate scan: %v\n", err)
		return 1
	}
	dest := *outDir
	if dest == "" {
		dest = filepath.Join(root, "scan-report")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		fmt.Fprintf(stderr, "corpos-gate scan: %v\n", err)
		return 1
	}
	write := func(p string, data []byte) error { return os.WriteFile(p, data, 0o644) }
	if err := scan.WriteReports(rep, dest, write); err != nil {
		fmt.Fprintf(stderr, "corpos-gate scan: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "corpos-gate scan: %d findings, %d duplicated blocks (%d across repos) in %d repos.\nReport: %s\n",
		rep.TotalFindings, rep.Clones, rep.CrossRepo, len(rep.Repos), filepath.Join(dest, "scan-report.md"))
	return 0
}

// scanRepos resolves the repos to scan: the --repos flag (relative to the
// working directory) wins, then scan.repos (relative to the repo holding
// gate.yml), then that repo alone. Each repo is named by its directory (a
// linked worktree by its main checkout's directory, see repoName), so two
// repos with the same name are rejected.
func scanRepos(flagValue string, configured []string, root string) ([]scan.Repo, error) {
	base, paths := root, configured
	if flagValue != "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		base, paths = wd, splitList(flagValue)
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	seen := map[string]string{}
	repos := make([]scan.Repo, 0, len(paths))
	for _, p := range paths {
		abs := p
		if !filepath.IsAbs(p) {
			abs = filepath.Join(base, p)
		}
		abs = filepath.Clean(abs)
		name := repoName(abs)
		if prev, dup := seen[name]; dup {
			return nil, fmt.Errorf("two repos share the name %q (%s and %s)", name, prev, abs)
		}
		seen[name] = abs
		repos = append(repos, scan.Repo{Name: name, Path: abs})
	}
	return repos, nil
}

// repoName names the repo at abs by its directory. A linked worktree takes its
// main checkout's name instead: its .git is a file reading
// "gitdir: <main>/.git/worktrees/<id>", and gate.yml's scan.ignore patterns
// are written against the main checkout's name ("app/..."), so a
// scan run from app-wt-<branch> must not rename the repo.
func repoName(abs string) string {
	raw, err := os.ReadFile(filepath.Join(abs, ".git"))
	if err != nil {
		return filepath.Base(abs) // a directory (main checkout) or no git at all
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "gitdir:"))
	sep := string(filepath.Separator) + ".git" + string(filepath.Separator) + "worktrees" + string(filepath.Separator)
	if i := strings.LastIndex(gitdir, sep); i > 0 {
		return filepath.Base(gitdir[:i])
	}
	return filepath.Base(abs)
}

// splitList splits a comma-separated flag value, dropping empty entries.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// firstPositive returns the first value above zero.
func firstPositive(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}
