package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// cmdSecrets runs the secrets check on its own, for repos that gate without a
// gate.yml (the public extraction repos' pre-commit hooks). It scans the
// staged diff for secret patterns and denylist terms and exits 1 on a hit.
//
// --denylist (default $CORPOS_GATE_PII_DENYLIST, else the repo's
// .pii-denylist) may be an absolute or ~/ path OUTSIDE the repo. That is the
// point for a public repo: the private terms it must never publish cannot be
// committed into it, so they live in a private file elsewhere.
// A missing denylist prints a warning and checks secrets only.
//
// --history scans every commit reachable from any ref instead — run it once
// before a repo's first public push.
//
//	corpos-gate secrets [--root <dir>] [--denylist <path>] [--history]
func cmdSecrets(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("secrets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "repo root (default: git toplevel of the cwd)")
	denylist := fs.String("denylist", os.Getenv("CORPOS_GATE_PII_DENYLIST"),
		"denylist file: repo-relative, absolute or ~/ (default: $CORPOS_GATE_PII_DENYLIST, else .pii-denylist)")
	history := fs.Bool("history", false, "scan every commit reachable from any ref, not the staged diff")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	repoRoot := *root
	if repoRoot == "" {
		out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			fmt.Fprintf(stderr, "corpos-gate secrets: not inside a git repo (%v)\n", err)
			return 2
		}
		repoRoot = strings.TrimSpace(string(out))
	}
	if path := gate.DenylistPath(repoRoot, *denylist); *denylist != "" {
		if _, err := os.Stat(path); err != nil {
			fmt.Fprintf(stderr, "corpos-gate secrets: denylist %s absent — checking secret patterns only\n", *denylist)
		}
	}

	env := gate.RunEnv{RepoRoot: repoRoot, Out: stdout}
	var res gate.Result
	if *history {
		res = gate.HistorySecrets(context.Background(), env, *denylist)
	} else {
		res = gate.StagedSecrets(context.Background(), env, *denylist)
	}
	if res.Err != nil {
		fmt.Fprintf(stderr, "corpos-gate secrets: %v\n", res.Err)
		return 2
	}
	if res.Output != "" {
		fmt.Fprintln(stdout, res.Output)
	}
	if !res.OK {
		if *history && strings.HasPrefix(res.Output, "git log failed") {
			return 2
		}
		return 1
	}
	return 0
}
