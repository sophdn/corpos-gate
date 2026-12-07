package gate

import (
	"context"
	"io"
	"os"
	"time"
)

// Result is the outcome of running a single Check.
type Result struct {
	Name    string // check name, e.g. "format", "coverage", a custom name
	Tier    Tier   // the tier the check is registered at
	OK      bool   // true if the check passed (a skipped check is also OK)
	Skipped bool   // true if the check was skipped (e.g. tool absent)
	// NoCache marks a result that depends on state the verdict cache key
	// does not cover, so a run containing it must not be stored as a cached
	// pass. A custom check's skip sets it.
	NoCache bool
	Output  string // captured combined stdout+stderr / explanatory text
	// Shortfalls lists each coverage floor a failing coverage check missed
	// (the aggregate and every package below its floor), so the last-run
	// summary can name the package and its margin without parsing Output.
	Shortfalls []CoverageShortfall
	Report     bool          // true if Output is a report to surface even when OK (e.g. mutation)
	Err        error         // non-nil only on an infrastructure failure to run
	Duration   time.Duration // wall-clock time the check took
}

// begin starts r as the Result of check name at tier and returns the func that
// stamps r.Duration with the time elapsed since. A check with a named Result
// return runs `defer res.begin(name, tier)()`, so every return path, including
// the RETURNED value, is stamped (an unnamed return would copy res before the
// deferred stamp ran).
func (r *Result) begin(name string, tier Tier) func() {
	*r = Result{Name: name, Tier: tier}
	start := time.Now()
	return func() { r.Duration = time.Since(start) }
}

// leadWith puts a one-line failure summary at the top of r.Output, so the
// first line printed under a failing check says what went wrong and what to
// do before the raw tool output does. An empty summary changes nothing. The
// failing checks that call it always carry output, so the summary is always
// followed by a newline and that output.
func (r *Result) leadWith(summary string) {
	if summary != "" {
		r.Output = summary + "\n" + r.Output
	}
}

// CoverageShortfall is one coverage floor a run missed. Package is an import
// path, or AggregateCoverage for the whole-run total.
type CoverageShortfall struct {
	Package string  `json:"package"`
	Percent float64 `json:"percent"`
	Floor   float64 `json:"floor"`
}

// AggregateCoverage is the CoverageShortfall.Package of the aggregate floor.
const AggregateCoverage = "(aggregate)"

// Check is one gate step. Run must be deterministic in its command
// construction — all IO flows through the injected RunEnv.Run so the
// construction can be exercised with a fake Runner.
type Check interface {
	Name() string
	Tier() Tier
	Run(ctx context.Context, env RunEnv) Result
}

// RunEnv carries the ambient inputs a Check needs: the repo root, the
// command Runner (injected so tests can fake it), an auxiliary-tool
// resolver, the progress-output sink, and the fail-fast toggle. Nil
// function/writer fields fall back to real defaults, so a caller can
// construct `RunEnv{RepoRoot: root}` and get production behavior.
type RunEnv struct {
	// RepoRoot is the absolute path to the repository root (the dir
	// holding gate.yml). Unit dirs are resolved relative to it; custom
	// checks run their shell command here.
	RepoRoot string
	// Run executes commands. nil → OSRunner.
	Run Runner
	// LookupTool resolves auxiliary binaries (e.g. golangci-lint). nil →
	// DefaultLookupTool.
	LookupTool func(name string) (string, bool)
	// Out receives the per-check progress lines. nil → os.Stdout.
	Out io.Writer
	// RunTier is the tier the gate is RUNNING at, as distinct from the tier a
	// check is registered at. Run sets it. Changed-package scoping (coverage
	// changed_scope, the race narrowing) applies only to a pre-commit RUN: a
	// check registered at pre-commit still covers its full scope when the gate
	// runs at pre-push or ci (a merge gate, CI). The zero value is pre-commit,
	// the scoped behavior, for callers that run a check directly.
	RunTier Tier
	// KeepGoing disables fail-fast: when true, Run executes every
	// selected check instead of stopping at the first failure. The
	// zero value (false) is the default fail-fast behavior.
	KeepGoing bool
}

func (e RunEnv) runner() Runner {
	if e.Run != nil {
		return e.Run
	}
	return OSRunner
}

func (e RunEnv) lookup(name string) (string, bool) {
	if e.LookupTool != nil {
		return e.LookupTool(name)
	}
	return DefaultLookupTool(name)
}

func (e RunEnv) out() io.Writer {
	if e.Out != nil {
		return e.Out
	}
	return os.Stdout
}

// funcCheck adapts a name, tier, and closure into a Check. It keeps the
// adapters declarative — each check is a closure over its own command
// construction — while sharing one interface implementation.
type funcCheck struct {
	name string
	tier Tier
	run  func(ctx context.Context, env RunEnv) Result
}

func (c funcCheck) Name() string { return c.name }
func (c funcCheck) Tier() Tier   { return c.tier }
func (c funcCheck) Run(ctx context.Context, env RunEnv) Result {
	return c.run(ctx, env)
}
