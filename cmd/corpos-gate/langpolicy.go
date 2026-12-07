package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sophdn/corpos-gate/internal/langpolicy"
)

// cmdLangpolicy runs the language-policy check on its own, for repos that do
// not run the full corpos-gate (they have no gate.yml — e.g. a Godot or Rust
// repo whose stack gate.yml cannot name). It reads .language-policy.toml at the
// repo root and checks the staged diff. It exits 1 on a hard breach, 0
// otherwise (advisory findings print but do not fail).
//
// With --all it checks every TRACKED file (git ls-files) instead of the staged
// diff, treating each as newly-added, so a disallowed file anywhere in the tree
// is a hard breach. This is the whole-tree completion check: green only once the
// last second-language file is gone. It does not apply the grandfather that
// spares a modified pre-existing breach — a completion check must report the
// files that remain, not excuse them.
//
//	corpos-gate langpolicy [--root <dir>] [--config <policy-path>] [--all]
func cmdLangpolicy(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("langpolicy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "repo root (default: git toplevel of the cwd)")
	config := fs.String("config", "", "policy file path (default: <root>/.language-policy.toml)")
	all := fs.Bool("all", false, "check every tracked file (git ls-files), not just the staged diff — the whole-tree completion check")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	repoRoot := *root
	if repoRoot == "" {
		out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			fmt.Fprintf(stderr, "corpos-gate langpolicy: not inside a git repo (%v)\n", err)
			return 2
		}
		repoRoot = strings.TrimSpace(string(out))
	}

	policyPath := *config
	if policyPath == "" {
		policyPath = filepath.Join(repoRoot, ".language-policy.toml")
	}
	data, err := os.ReadFile(policyPath)
	if err != nil {
		fmt.Fprintf(stdout, "language-policy: %s absent — skipped\n", filepath.Base(policyPath))
		return 0
	}
	pol, perr := langpolicy.Parse(data)
	if perr != nil {
		fmt.Fprintln(stderr, perr.Error())
		return 1
	}

	var files []langpolicy.File
	if *all {
		cmd := exec.Command("git", "ls-files")
		cmd.Dir = repoRoot
		out, gerr := cmd.Output()
		if gerr != nil {
			fmt.Fprintf(stderr, "corpos-gate langpolicy: git ls-files failed: %v\n", gerr)
			return 2
		}
		files = trackedFilesAsAdded(string(out))
	} else {
		cmd := exec.Command("git", "diff", "--cached", "--name-status", "-M", "--diff-filter=ACMR")
		cmd.Dir = repoRoot
		diff, gerr := cmd.Output()
		if gerr != nil {
			fmt.Fprintf(stderr, "corpos-gate langpolicy: git diff failed: %v\n", gerr)
			return 2
		}
		files = langpolicy.ParseNameStatus(string(diff))
	}

	var hard int
	for _, f := range pol.Check(files) {
		if f.Verdict == langpolicy.Advisory {
			fmt.Fprintf(stdout, "  ~ %s: %s\n", f.Path, f.Reason)
			continue
		}
		hard++
		fmt.Fprintf(stdout, "  x %s: %s\n", f.Path, f.Reason)
	}
	if hard > 0 {
		fmt.Fprintf(stdout, "language-policy BREACH: %d file(s). Write it in the primary language, "+
			"or, if the platform forces the secondary language, declare a carve-out in .language-policy.toml.\n", hard)
		return 1
	}
	return 0
}

// trackedFilesAsAdded turns `git ls-files` output into a file set with every
// path marked Added. --all uses this: the whole-tree completion check treats
// each remaining tracked file as a new breach candidate, so a disallowed file
// that predates the policy is reported rather than grandfathered.
func trackedFilesAsAdded(out string) []langpolicy.File {
	var files []langpolicy.File
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		files = append(files, langpolicy.File{Path: line, Status: langpolicy.Added})
	}
	return files
}
