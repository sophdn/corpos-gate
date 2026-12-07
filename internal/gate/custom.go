package gate

import (
	"context"
	"strings"
	"time"
)

// SkipMarker is the line prefix a custom check prints to report that it
// skipped. A custom check that exits 0 and prints a line starting with
// "GATE-SKIP:" is a SKIP, not a PASS, and the rest of that line is the
// reason. The prefix is distinctive on purpose: a bare "SKIP:" would match
// ordinary tool output. A non-zero exit is still a FAIL, marker or not.
const SkipMarker = "GATE-SKIP:"

// CustomChecks builds a Check per custom entry in cfg. Each runs its
// command via `sh -c "<cmd>"` in the repo root and FAILS on a non-zero
// exit, capturing the combined output. This is the stack-agnostic
// escape hatch for repo-specific guards the adapters don't model.
//
// A custom skip is never cached as a pass (Result.NoCache): why a script
// skips (a missing node_modules, an absent tool) is state outside the
// verdict cache key, so a later run of the same tree must run it again.
func CustomChecks(cfg *Config) []Check {
	var checks []Check
	for _, cu := range cfg.Custom {
		cu := cu
		tier := tierOf(cu.Tier)
		checks = append(checks, funcCheck{cu.Name, tier, func(ctx context.Context, env RunEnv) Result {
			start := time.Now()
			out, code, err := env.runner()(ctx, env.RepoRoot, "sh", "-c", cu.Cmd)
			res := Result{Name: cu.Name, Tier: tier, Duration: time.Since(start), Output: out, Err: err}
			res.OK = err == nil && code == 0
			if res.OK {
				if reason, ok := customSkipReason(out); ok {
					res.Skipped, res.NoCache, res.Output = true, true, reason
				}
			}
			return res
		}})
	}
	return checks
}

// customSkipReason reports whether out carries a SkipMarker line, and the
// reason after it (or a stock reason when the line has none).
func customSkipReason(out string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), SkipMarker)
		if !ok {
			continue
		}
		if reason := strings.TrimSpace(rest); reason != "" {
			return reason, true
		}
		return "skipped (no reason given)", true
	}
	return "", false
}
