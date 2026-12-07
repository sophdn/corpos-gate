// Command corpos-gate is the CLI front-end for the stack-agnostic gate
// orchestrator (internal/gate). It loads gate.yml, resolves the check
// plan for a tier, and either prints it (`plan`) or runs it (`run`).
//
// Usage:
//
//	corpos-gate run  --tier=pre-commit|pre-push|ci [--config <path>] [--skip <a,b> | --only <a,b>] [--list] [--no-cache]
//	corpos-gate plan --tier=pre-commit|pre-push|ci [--config <path>] [--skip <a,b> | --only <a,b>]
//	corpos-gate key  --tier=pre-commit|pre-push|ci [--config <path>] [--skip <a,b> | --only <a,b>]
//	corpos-gate pre-push [--config <path>] [--skip <a,b>] [--refuse-remote <a,b>] [<remote> <url>]
//	corpos-gate init [dir]
//	corpos-gate secrets [--root <dir>] [--denylist <path>] [--history]
//	corpos-gate langpolicy [--root <dir>] [--config <policy-path>] [--all]
//	corpos-gate scan [--repos <a,b>] [--out <dir>] [--top N] [--config <path>]
//	corpos-gate coverage [--config <path>] [--base <ref>]
//
// With no --config, gate.yml is found by walking up from the current
// directory, then falling back to `git rev-parse --show-toplevel`.
// `run` exits 0 when every selected check passes, 1 on any failure.
// `init` wires gate-only hooks + a starter gate.yml into a repo.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// gitSHA and builtAtUnix are populated at build time via -ldflags -X, so a
// consumer can answer "which build am I gating with?" without re-deriving it
// from a checksum. The defaults mark an un-stamped build (a bare `go build`).
var (
	gitSHA      = "unversioned"
	builtAtUnix = "0"
)

// resolveVersion returns the (sha, builtAtUnix) pair the version line reports.
// The ldflags -X stamp is authoritative: whenever gitSHA is set it is returned
// verbatim, so a Makefile/CI build reports its injected SHA unchanged. Only an
// un-stamped binary (gitSHA still the "unversioned" default, i.e. `go install
// module@version` or a bare `go build`) falls back to the build metadata the Go
// toolchain embeds: the VCS revision/time when present, else the module
// version. It takes the BuildInfo explicitly so the fallback is unit-testable
// without depending on how the test binary itself was built.
func resolveVersion(info *debug.BuildInfo, ok bool) (string, string) {
	sha, builtAt := gitSHA, builtAtUnix
	if sha != "unversioned" || !ok || info == nil {
		return sha, builtAt
	}
	var vcsRev, vcsTime string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			vcsRev = s.Value
		case "vcs.time":
			vcsTime = s.Value
		}
	}
	switch {
	case vcsRev != "":
		sha = vcsRev
	case info.Main.Version != "" && info.Main.Version != "(devel)":
		sha = info.Main.Version
	}
	if vcsTime != "" {
		if t, err := time.Parse(time.RFC3339, vcsTime); err == nil {
			builtAt = strconv.FormatInt(t.Unix(), 10)
		}
	}
	return sha, builtAt
}

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

// versionLine is the exact `corpos-gate version` stdout payload. The exact
// format is pinned by a test.
func versionLine() string {
	sha, builtAt := resolveVersion(debug.ReadBuildInfo())
	return fmt.Sprintf("corpos-gate %s built %s\n", sha, builtAt)
}

// runCLI is the testable entry point: it takes the arg slice (without
// argv[0]) and the output writers, and returns the process exit code.
func runCLI(args []string, stdout, stderr io.Writer) int {
	return runCLIIn(args, os.Stdin, stdout, stderr)
}

// runCLIIn is runCLI with an injectable stdin, which only `pre-push` reads
// (git's per-ref lines).
func runCLIIn(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		usage(stderr)
		return 2
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "run":
		return cmdRun(rest, stdout, stderr)
	case "pre-push":
		return cmdPrePush(rest, stdin, stdout, stderr)
	case "key":
		return cmdKey(rest, stdout, stderr)
	case "plan":
		return cmdPlan(rest, stdout, stderr)
	case "init":
		return cmdInit(rest, stdout, stderr)
	case "secrets":
		return cmdSecrets(rest, stdout, stderr)
	case "langpolicy":
		return cmdLangpolicy(rest, stdout, stderr)
	case "scan":
		return cmdScan(rest, stdout, stderr)
	case "coverage":
		return cmdCoverage(rest, stdout, stderr)
	case "version", "-version", "--version":
		fmt.Fprint(stdout, versionLine())
		return 0
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "corpos-gate: unknown subcommand %q\n", sub)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `corpos-gate — stack-agnostic gate orchestrator

Usage:
  corpos-gate run  --tier=pre-commit|pre-push|ci [--config <path>] [--skip <a,b> | --only <a,b>] [--list] [--no-cache]
  corpos-gate plan --tier=pre-commit|pre-push|ci [--config <path>] [--skip <a,b> | --only <a,b>]
  corpos-gate key  --tier=pre-commit|pre-push|ci [--config <path>] [--skip <a,b> | --only <a,b>]
  corpos-gate pre-push [--config <path>] [--skip <a,b>] [--refuse-remote <a,b>] [<remote> <url>]
  corpos-gate init [dir]
  corpos-gate secrets [--root <dir>] [--denylist <path>] [--history]
  corpos-gate langpolicy [--root <dir>] [--config <policy-path>] [--all]
  corpos-gate scan [--repos <a,b>] [--out <dir>] [--top N] [--config <path>]
  corpos-gate coverage [--config <path>] [--base <ref>]
  corpos-gate version

  run        execute the check plan for the tier; exit 1 on any failure.
             A pass is cached by tree + gate.yml + binary + tier + skip set +
             declared env inputs for 12h, so re-running an unchanged tree
             prints "cached PASS" (never in CI; --no-cache forces a full run).
             Every run writes <git-dir>/corpos-gate/last-run.json and names it
             on its last line; a failure's full output is kept under
             <git-dir>/corpos-gate/failures/
  plan       print the resolved ordered check plan without executing
  key        print the verdict-cache key run would store a pass under (tree +
             gate.yml + binary + tier + skip set + declared env), running
             nothing; a wrapper script uses it to remember its own pass for
             the same inputs
  pre-push   the body of a git pre-push hook (exec corpos-gate pre-push "$@"):
             skips a push whose every ref is a deletion, refuses a push to a
             remote URL matching --refuse-remote, else runs the pre-push tier
  init       install gate-only hooks + a starter gate.yml into a repo (idempotent)
  secrets    scan the staged diff (or, with --history, every commit) for secrets
             and denylisted terms; needs no gate.yml. The denylist may live
             outside the repo (absolute or ~/ path, or $CORPOS_GATE_PII_DENYLIST)
  langpolicy check the staged diff (or, with --all, every tracked file) against
             .language-policy.toml; needs no gate.yml
  scan       write a ranked optimization report (duplication, findings,
             hotspots); on demand, not a gate tier
  coverage   diff-coverage report (go stack): for the packages your changes
             affect, each one's coverage and margin against its per-package
             floor or exemption, plus the uncovered statements on lines changed
             versus --base (default main); exit 1 when a package is below floor
  version    print the build SHA + build time of this binary

  tiers are a superset: ci ⊃ pre-push ⊃ pre-commit
  --skip  comma-separated check names to omit from the plan (e.g. --skip=vuln)
  --only  comma-separated check names to keep, omitting every other check in
          the tier (e.g. --only=vuln re-runs one check with the gate's own
          config); a name not in the tier's plan is an error; not with --skip
`)
}

// cmdRun handles `corpos-gate run`.
func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tierStr := fs.String("tier", "pre-commit", "gate tier to run: pre-commit, pre-push, or ci")
	configPath := fs.String("config", "", "path to gate.yml (default: found by walking up / git root)")
	skipStr := fs.String("skip", "", "comma-separated check names to omit (e.g. vuln)")
	onlyStr := fs.String("only", "", "comma-separated check names to keep; every other check in the tier is omitted")
	list := fs.Bool("list", false, "print the resolved plan without executing (same as `plan`)")
	noCache := fs.Bool("no-cache", false, "run every check even when this exact tree already passed (the pass is still recorded)")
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
	if *list {
		printPlan(stdout, cfg, tier, skip)
		return 0
	}
	planned := gate.Plan(cfg, tier, skip)

	// Verdict cache: an identical tree, gate.yml, gate binary, tier, skip set
	// and declared env inputs that already passed is not re-gated.
	// loadForCmd already resolved this path once, so it cannot fail here.
	cfgPath, _ := findConfig(*configPath)
	rec := newRunRecorder(root, cfgPath, tier, skip, cfg.EnvInputs(), *noCache, stderr)
	if rec.serveCached(planned, stdout) {
		return 0
	}

	// Serialize concurrent heavy gate runs on this machine: two full test
	// suites at once double the CPU and disk load and can push timing-bound
	// tests over their timeouts, false-failing a tree that passes alone. The
	// lock is taken only for the heavy tiers (pre-push/ci), after the cache
	// check so a cached run never waits; pre-commit stays lock-free so a fast
	// commit is never blocked behind a long run.
	release, lerr := gateLockForTier(tier, stderr)
	if lerr != nil {
		fmt.Fprintf(stderr, "corpos-gate: could not acquire the gate lock: %v\n", lerr)
		return 1
	}
	defer release()

	// The run's output is also captured, so a failure's full log survives
	// the terminal scrollback.
	var captured bytes.Buffer
	env := gate.RunEnv{RepoRoot: root, Out: io.MultiWriter(stdout, &captured)}
	results, ok, err := gate.Run(context.Background(), cfg, tier, env, skip)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: [tier=%s] %v\n", tier, err)
		fmt.Fprintf(&captured, "corpos-gate: [tier=%s] %v\n", tier, err)
		rec.finish(planned, results, false, err, fmt.Sprintf("[corpos-gate] ERROR — tier=%s: %v", tier, err), captured.String(), stdout)
		return 1
	}
	verdict := summarize(tier, planned, results, ok)
	fmt.Fprintln(stdout, verdict)
	captured.WriteString(verdict + "\n")
	rec.finish(planned, results, ok, nil, verdict, captured.String(), stdout)
	if !ok {
		return 1
	}
	return 0
}

// summarize renders the one-line verdict that closes a run.
//
// The old text was "PASS — all checks passed" / "FAIL — one or
// more checks failed", naming neither the TIER nor the failing check. Two
// consequences:
//
//   - A `git commit` immediately followed by a `git push` prints the
//     pre-commit hook's PASS and then the pre-push hook's FAIL, adjacent
//     in the terminal, from two different processes. It reads as a single
//     run reporting "all checks passed" and "one or more checks failed"
//     back to back, and the apparent contradiction sent two separate
//     investigations looking for a bug in the gate. Naming the tier makes
//     the two lines legibly distinct.
//   - The PASS line listed only the checks the pre-commit tier runs, so
//     the two slow pre-push checks looked like they had been silently
//     dropped. Counting the plan makes the scope explicit.
//
// The FAIL line now names the check that failed, so a reader who kept only
// the tail of the output still knows what to look at.
func summarize(tier gate.Tier, planned []gate.PlanEntry, results []gate.Result, ok bool) string {
	if ok {
		return fmt.Sprintf("[corpos-gate] PASS — tier=%s: all %d checks passed (%s)",
			tier, len(planned), checkNames(planned))
	}
	var failed []string
	for _, r := range results {
		if !r.OK && !r.Skipped {
			failed = append(failed, r.Name)
		}
	}
	verdict := fmt.Sprintf("[corpos-gate] FAIL — tier=%s: %s failed",
		tier, strings.Join(failed, ", "))
	if notRun := len(planned) - len(results); notRun > 0 {
		verdict += fmt.Sprintf("; %d of %d checks not run (fail-fast stopped the plan)",
			notRun, len(planned))
	}
	return verdict
}

// checkNames renders a plan's check names in execution order, so the PASS
// line states exactly what was covered rather than leaving the reader to
// infer it from progress lines that may have scrolled away.
func checkNames(planned []gate.PlanEntry) string {
	names := make([]string, 0, len(planned))
	for _, e := range planned {
		names = append(names, e.Name)
	}
	return strings.Join(names, " · ")
}

// cmdPlan handles `corpos-gate plan`.
func cmdPlan(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tierStr := fs.String("tier", "pre-commit", "gate tier to plan: pre-commit, pre-push, or ci")
	configPath := fs.String("config", "", "path to gate.yml (default: found by walking up / git root)")
	skipStr := fs.String("skip", "", "comma-separated check names to omit (e.g. vuln)")
	onlyStr := fs.String("only", "", "comma-separated check names to keep; every other check in the tier is omitted")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, _, tier, code := loadForCmd(*configPath, *tierStr, stderr)
	if cfg == nil {
		return code
	}
	skip, code := resolveSkip(cfg, tier, *skipStr, *onlyStr, stderr)
	if code != 0 {
		return code
	}
	printPlan(stdout, cfg, tier, skip)
	return 0
}

// parseSkip splits a comma-separated --skip value into a clean list of
// check names, dropping empty tokens and surrounding whitespace so that
// "", "vuln", and "vuln, build" all parse sensibly.
func parseSkip(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, tok := range strings.Split(s, ",") {
		if t := strings.TrimSpace(tok); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// loadForCmd resolves the config path, loads it, and parses the tier.
// On any error it writes to stderr and returns a nil config plus the
// exit code to use; on success it returns the config, repo root, tier,
// and 0.
func loadForCmd(configPath, tierStr string, stderr io.Writer) (*gate.Config, string, gate.Tier, int) {
	tier, err := gate.ParseTier(tierStr)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: %v\n", err)
		return nil, "", 0, 2
	}
	path, err := findConfig(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: %v\n", err)
		return nil, "", 0, 1
	}
	cfg, err := gate.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: %v\n", err)
		return nil, "", 0, 1
	}
	root, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate: %v\n", err)
		return nil, "", 0, 1
	}
	return cfg, root, tier, 0
}

// printPlan renders the resolved plan for a tier, omitting any check
// named in skip.
func printPlan(w io.Writer, cfg *gate.Config, tier gate.Tier, skip []string) {
	entries := gate.Plan(cfg, tier, skip)
	fmt.Fprintf(w, "corpos-gate plan — tier=%s (%d checks)\n", tier, len(entries))
	for i, e := range entries {
		fmt.Fprintf(w, "  %d. %-24s [%s]\n", i+1, e.Name, e.Tier)
	}
}

// findConfig resolves the gate.yml path: an explicit --config wins;
// otherwise walk up from CWD looking for gate.yml, then fall back to the
// git repo root.
func findConfig(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if dir, err := os.Getwd(); err == nil {
		for {
			p := filepath.Join(dir, "gate.yml")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	if out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output(); err == nil {
		p := filepath.Join(strings.TrimSpace(string(out)), "gate.yml")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("gate.yml not found (pass --config, or run from within the repo)")
}

// resolveSkip turns the --skip and --only flags into the skip list the gate
// core takes. --only keeps the named checks and skips every other check in
// the tier's plan, so a single-check re-run uses the gate's own config, flags
// and verdict cache key. A name --only gives that is not in the tier's plan is
// a usage error (exit 2), as is giving both flags.
func resolveSkip(cfg *gate.Config, tier gate.Tier, skipStr, onlyStr string, stderr io.Writer) ([]string, int) {
	skip, only := parseSkip(skipStr), parseSkip(onlyStr)
	if len(only) == 0 {
		return skip, 0
	}
	if len(skip) > 0 {
		fmt.Fprintln(stderr, "corpos-gate: --only and --skip cannot be combined")
		return nil, 2
	}
	keep := make(map[string]bool, len(only))
	for _, n := range only {
		keep[n] = true
	}
	var omit []string
	for _, e := range gate.Plan(cfg, tier, nil) {
		if keep[e.Name] {
			delete(keep, e.Name)
			continue
		}
		omit = append(omit, e.Name)
	}
	if len(keep) > 0 {
		var unknown []string
		for _, n := range only {
			if keep[n] {
				unknown = append(unknown, n)
			}
		}
		fmt.Fprintf(stderr, "corpos-gate: --only names %s, not in the tier=%s plan (see corpos-gate plan --tier=%s)\n",
			strings.Join(unknown, ", "), tier, tier)
		return nil, 2
	}
	return omit, 0
}
