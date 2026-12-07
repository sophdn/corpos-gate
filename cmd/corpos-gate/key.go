package main

// `corpos-gate key`: print the verdict-cache key for a tier
// without running a check. The key is the one `run` stores a pass record
// under (see verdict.go), so a wrapper script that runs its own stages around
// the gate (a repo's own pre-commit script) can remember "this exact
// tree, config, gate binary, tier and skip set already passed every stage"
// and skip its read-only stages on a repeat. The key is a pure function of
// the inputs; whether to trust a remembered pass (CI never does) is the
// caller's decision.

import (
	"flag"
	"fmt"
	"io"
)

// cmdKey handles `corpos-gate key`. Exit 0 prints the 64-hex key; 1 when no
// key can be computed (no git repo, an unreadable tree); 2 on a usage error.
func cmdKey(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tierStr := fs.String("tier", "pre-commit", "gate tier: pre-commit, pre-push, or ci")
	configPath := fs.String("config", "", "path to gate.yml (default: found by walking up / git root)")
	skipStr := fs.String("skip", "", "comma-separated check names omitted from the run")
	onlyStr := fs.String("only", "", "comma-separated check names kept in the run")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, root, tier, code := loadForCmd(*configPath, *tierStr, stderr)
	if cfg == nil {
		return code
	}
	skip, code := resolveSkip(cfg, tier, *skipStr, *onlyStr, stderr)
	if code != 0 {
		return code
	}
	cfgPath, _ := findConfig(*configPath)
	repo := resolveGateRepo(root)
	if repo == nil {
		fmt.Fprintf(stderr, "corpos-gate: no verdict key: %s is not in a git working tree\n", root)
		return 1
	}
	in, err := repo.inputs(cfgPath, skip, cfg.EnvInputs())
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: no verdict key: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, in.key(tier))
	return 0
}
