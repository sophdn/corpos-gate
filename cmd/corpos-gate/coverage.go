package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// cmdCoverage handles `corpos-gate coverage`: the diff-coverage report. It
// measures the packages a branch's changes affect (changed packages plus their
// dependents, the coverage check's own scope), prints each one's percent and
// margin against its per-package floor or exemption, and lists the uncovered
// statements on lines changed versus --base. Exit 0 when every affected
// package meets its floor, 1 when one does not (or the run failed), 2 on a
// usage error.
func cmdCoverage(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("coverage", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to gate.yml (default: found by walking up / git root)")
	base := fs.String("base", "main", "ref the changes are measured against (merge-base with HEAD)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "corpos-gate coverage: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	// The tier is irrelevant to the report; pre-commit only satisfies loadForCmd.
	cfg, root, _, code := loadForCmd(*configPath, "pre-commit", stderr)
	if cfg == nil {
		return code
	}
	rep, err := gate.DiffCoverage(context.Background(), cfg, gate.RunEnv{RepoRoot: root}, *base)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate coverage: %v\n", err)
		return 1
	}
	rep.Write(stdout)
	if !rep.OK() {
		fmt.Fprintln(stdout, "\n[corpos-gate] coverage: FAIL — a package is below its floor (see needed)")
		return 1
	}
	fmt.Fprintln(stdout, "\n[corpos-gate] coverage: PASS — every affected package meets its floor")
	return 0
}
