package gate

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// goCheckOrder is the stable execution order for the go-stack checks.
// GoChecks emits enabled checks in this order so a run is reproducible
// and the plan is legible.
var goCheckOrder = []string{
	"format", "vet", "lint", "deadcode", "nilaway", "chmod-root-skip", "root-proof-tests", "build", "test", "coverage", "vuln", "mutation",
}

// GoChecks builds one Check per ENABLED go-stack check in cfg, in the
// canonical goCheckOrder, parameterized by each unit's dir + tags and
// (for coverage) the configured floor and scope. When more than one
// unit is configured, each check name is suffixed with the unit dir so
// results stay distinguishable.
func GoChecks(cfg *Config) []Check {
	var checks []Check
	multi := len(cfg.Units) > 1
	for _, name := range goCheckOrder {
		cc, ok := cfg.Checks[name]
		if !ok || !cc.Enabled {
			continue
		}
		tier := tierOf(cc.Tier)
		for _, unit := range cfg.Units {
			label := name
			if multi {
				label = name + ":" + unit.Dir
			}
			if c := buildGoCheck(name, label, tier, cc, unit); c != nil {
				checks = append(checks, c)
			}
		}
	}
	return checks
}

// buildGoCheck constructs the Check for one (checkName, unit) pair.
func buildGoCheck(name, label string, tier Tier, cc CheckConfig, unit Unit) Check {
	switch name {
	case "format":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runFormat(ctx, env, label, tier, unit)
		}}
	case "chmod-root-skip":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runChmodRootSkip(ctx, env, label, tier, unit)
		}}
	case "root-proof-tests":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runRootProofTests(ctx, env, label, tier, unit)
		}}
	case "vet":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			// vet has no meaningful -race variant; always race=false.
			return runGoSimple(ctx, env, label, tier, unit, "vet", false)
		}}
	case "lint":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runLint(ctx, env, label, tier, unit, cc)
		}}
	case "deadcode":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runDeadcode(ctx, env, label, tier, unit, cc)
		}}
	case "nilaway":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runNilaway(ctx, env, label, tier, unit, cc)
		}}
	case "build":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			// build has no meaningful -race variant; always race=false.
			return runGoSimple(ctx, env, label, tier, unit, "build", false)
		}}
	case "test":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			// The test check honors cc.Race so a repo running tests
			// WITHOUT a coverage floor can still opt into -race.
			return runGoSimple(ctx, env, label, tier, unit, "test", cc.Race)
		}}
	case "coverage":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runCoverage(ctx, env, label, tier, unit, cc)
		}}
	case "vuln":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runVuln(ctx, env, label, tier, unit, cc)
		}}
	case "mutation":
		return funcCheck{label, tier, func(ctx context.Context, env RunEnv) Result {
			return runMutation(ctx, env, label, tier, unit, cc)
		}}
	}
	return nil
}

// unitDir resolves the absolute working directory for a unit.
func unitDir(env RunEnv, unit Unit) string {
	return filepath.Join(env.RepoRoot, unit.Dir)
}

// goTagArgs prefixes -tags <tags> when tags are configured.
func goTagArgs(tags string, rest ...string) []string {
	if tags != "" {
		return append([]string{"-tags", tags}, rest...)
	}
	return rest
}

// runFormat runs `gofmt -l .` and FAILS if any file is listed (i.e.
// stdout is non-empty), which means the tree carries gofmt drift.
func runFormat(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit) Result {
	start := time.Now()
	out, code, err := env.runner()(ctx, unitDir(env, unit), "gofmt", "-l", ".")
	res := Result{Name: name, Tier: tier, Duration: time.Since(start), Output: out, Err: err}
	if err != nil {
		return res
	}
	trimmed := strings.TrimSpace(out)
	if code != 0 || trimmed != "" {
		res.OK = false
		if trimmed != "" {
			res.Output = "unformatted files:\n" + trimmed
		}
		return res
	}
	res.OK = true
	return res
}

// runGoSimple runs `go <sub> [-tags <tags>] [-race] <scope>` in the unit
// dir and FAILS on non-zero exit. Covers vet, build, and test. race is
// only ever set for the test sub (see buildGoCheck); -race roughly
// doubles suite runtime, so it is opt-in per gate.yml.
//
// When race is enabled AND the gate RUNS at the pre-commit tier (env.RunTier), the
// scope is narrowed to only the CHANGED Go packages (raceScope) so the
// race detector stays off the whole-tree hot path — keeping pre-commit
// fast. If nothing Go changed, the check SKIPs. At pre-push/ci (or with
// race off) the scope is the full ./... as before.
func runGoSimple(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, sub string, race bool) Result {
	start := time.Now()
	scope, skip, err := raceScope(ctx, env, unit, race, []string{"./..."})
	if err != nil {
		return Result{Name: name, Tier: tier, Duration: time.Since(start), Err: err}
	}
	if skip {
		return Result{
			Name: name, Tier: tier, Duration: time.Since(start),
			OK: true, Skipped: true, Output: noChangedGoNote,
		}
	}
	rest := []string{}
	if race {
		rest = append(rest, "-race")
	}
	rest = append(rest, scope...)
	args := append([]string{sub}, goTagArgs(unit.Tags, rest...)...)
	out, code, err := env.runner()(ctx, unitDir(env, unit), "go", args...)
	res := Result{Name: name, Tier: tier, Duration: time.Since(start), Output: out, Err: err}
	res.OK = err == nil && code == 0
	return res
}

// noChangedGoNote is the SKIP explanation a pre-commit race run emits
// when git reports no changed Go packages.
const noChangedGoNote = "no changed Go packages — skipping race run (pre-commit scope)"

// raceScope decides the package scope for a possibly-race check. When
// race is enabled and the gate runs at pre-commit (env.RunTier), it resolves the CHANGED Go
// packages (fast scope) and reports skip=true when none changed;
// otherwise it returns defaultScope unchanged (full-tree ./... or the
// coverage-configured scope). This is the single place the "scope race
// to what changed on pre-commit" rule lives, shared by the test and
// coverage checks.
func raceScope(ctx context.Context, env RunEnv, unit Unit, race bool, defaultScope []string) (scope []string, skip bool, err error) {
	if !race || env.RunTier != TierPreCommit {
		return defaultScope, false, nil
	}
	pkgs, err := changedGoPackages(ctx, env, unit)
	if err != nil {
		return nil, false, err
	}
	if len(pkgs) == 0 {
		return nil, true, nil
	}
	return pkgs, false, nil
}

// runLint runs `golangci-lint config verify`, then
// `golangci-lint run ./...`.
//
// When cc.GolangciVersion is set, both commands run the pinned release via
// `go run <module>@<version>`, the same way runVuln pins govulncheck. The repo
// then lints with exactly the version its config was written for, whatever is
// installed on the machine, and the binary cannot be missing or drift from the
// pin. Each repo moves to a new release by changing its own pin.
//
// Without a pin it falls back to the golangci-lint on PATH (→ GOPATH/bin →
// ~/go/bin). A missing binary FAILS the check: a lint stage that passes
// because the linter never ran is a fail-open gate.
func runLint(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, cc CheckConfig) Result {
	start := time.Now()
	bin, prefix := "go", []string{"run", golangciPackage(cc.GolangciVersion)}
	if cc.GolangciVersion == "" {
		found := false
		bin, found = env.lookup("golangci-lint")
		if !found {
			return Result{
				Name: name, Tier: tier, Duration: time.Since(start),
				OK:     false,
				Output: "golangci-lint not installed, and the lint check sets no golangci_version pin. Set golangci_version on the lint check in gate.yml (recommended), or install the release the repo's .golangci.yml targets.",
			}
		}
		prefix = nil
	}
	lintArgs := func(args ...string) []string { return append(append([]string{}, prefix...), args...) }
	dir := unitDir(env, unit)
	// config verify FIRST: a config key the running release does
	// not know silently falls back to default behavior, so verify fails
	// loudly on the actionable config error rather than the misleading
	// downstream `run` output.
	vOut, vCode, vErr := env.runner()(ctx, dir, bin, lintArgs("config", "verify")...)
	if vErr != nil {
		return Result{Name: name, Tier: tier, Duration: time.Since(start), Output: vOut, Err: vErr}
	}
	if vCode != 0 {
		return Result{
			Name: name, Tier: tier, Duration: time.Since(start),
			OK: false, Output: "golangci-lint config verify failed:\n" + vOut,
		}
	}
	out, code, err := env.runner()(ctx, dir, bin, lintArgs("run", "./...")...)
	res := Result{Name: name, Tier: tier, Duration: time.Since(start), Output: out, Err: err}
	res.OK = err == nil && code == 0
	return res
}

// golangciPackage returns the `go run` target for a pinned golangci-lint
// release. Releases from v2 on live under a /vN module path; v1 does not.
func golangciPackage(version string) string {
	const base = "github.com/golangci/golangci-lint"
	major, _, _ := strings.Cut(strings.TrimPrefix(version, "v"), ".")
	if major == "" || major == "0" || major == "1" {
		return base + "/cmd/golangci-lint@" + version
	}
	return base + "/v" + major + "/cmd/golangci-lint@" + version
}

// runCoverage runs `go test [-tags] [-race] -coverprofile=<tmp> <scope>`,
// then `go tool cover -func=<tmp>`, parses the `total:` percentage, and
// FAILS if it is below the configured floor. The temp profile is
// cleaned up before return. When cc.Race is set, `-race` is added to the
// SAME run — Go supports `-race -coverprofile` together, so one pass does
// both race detection and coverage. -race roughly doubles suite runtime,
// so it is opt-in per gate.yml.
func runCoverage(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, cc CheckConfig) (res Result) {
	start := time.Now()
	res = Result{Name: name, Tier: tier}
	// Named return so this deferred Duration stamp reaches the RETURNED
	// value (an unnamed return copies res before the defer mutates it).
	defer func() { res.Duration = time.Since(start) }()

	changedScoped := cc.ChangedScope && env.RunTier == TierPreCommit
	scopePkgs, skip, err := selectCoverageScope(ctx, env, unit, cc, changedScoped)
	if err != nil {
		res.Err = err
		return res
	}
	if skip {
		res.OK = true
		res.Skipped = true
		res.Output = noChangedGoNote
		return res
	}

	tmp, err := os.CreateTemp("", "corpos-gate-cover-*.out")
	if err != nil {
		res.Err = fmt.Errorf("create coverage temp file: %w", err)
		return res
	}
	profile := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(profile) }()

	measured, ok := runCoverProfile(ctx, env, unit, cc, scopePkgs, profile, &res)
	if !ok {
		return res
	}
	floor := float64(cc.Floor)
	judgeAggregate(&res, measured, floor, changedScoped)

	// Per-package floor, when configured. Runs even if the aggregate
	// already failed, so one run reports BOTH kinds of shortfall rather
	// than making the author fix the aggregate to discover the packages.
	if cc.PackageFloor > 0 {
		appendPackageFloor(&res, profile, cc, measured >= floor && !changedScoped, measured)
	}
	return res
}

// selectCoverageScope picks the packages the coverage run covers. With
// changed_scope set, a PRE-COMMIT run covers only the changed Go packages plus
// their dependents (affectedGoPackages) so the per-commit gate stays
// proportional to the edit; at pre-push/ci it uses the full configured scope.
// Without changed_scope, the race-run narrowing applies as before. Either
// narrowing reports skip when nothing Go changed.
func selectCoverageScope(ctx context.Context, env RunEnv, unit Unit, cc CheckConfig, changedScoped bool) (pkgs []string, skip bool, err error) {
	if changedScoped {
		pkgs, err = affectedGoPackages(ctx, env, unit)
		if err != nil {
			return nil, false, err
		}
		if len(pkgs) == 0 {
			return nil, true, nil
		}
		// Repo-wide guard packages run on every scoped commit; go test runs
		// a package once even when two patterns name it.
		return append(pkgs, cc.AlwaysInclude...), false, nil
	}
	scope := cc.Scope
	if scope == "" {
		scope = "./..."
	}
	return raceScope(ctx, env, unit, cc.Race, []string{scope})
}

// applyTestEnv sets each test_env variable the gate's environment leaves
// unset, expanding "{root}" to root, and returns the func that unsets them
// again. Checks run one at a time, so the process environment is the
// coverage run's.
func applyTestEnv(root string, vars map[string]string) (restore func()) {
	var set []string
	for name, v := range vars {
		if _, ok := os.LookupEnv(name); ok {
			continue
		}
		if os.Setenv(name, strings.ReplaceAll(v, "{root}", root)) == nil {
			set = append(set, name)
		}
	}
	return func() {
		for _, name := range set {
			_ = os.Unsetenv(name)
		}
	}
}

// runCoverProfile runs `go test [-tags] [-race] [-timeout] -coverprofile=<profile>`
// over scopePkgs, then `go tool cover -func`, and returns the parsed total. On
// any failure it fills res (exec error, failed test, cover failure,
// unparseable total) and returns ok=false.
func runCoverProfile(ctx context.Context, env RunEnv, unit Unit, cc CheckConfig, scopePkgs []string, profile string, res *Result) (measured float64, ok bool) {
	dir := unitDir(env, unit)
	rest := []string{}
	if cc.Race {
		rest = append(rest, "-race")
	}
	if cc.TestTimeout != "" {
		rest = append(rest, "-timeout="+cc.TestTimeout)
	}
	rest = append(rest, "-coverprofile="+profile)
	rest = append(rest, scopePkgs...)
	testArgs := append([]string{"test"}, goTagArgs(unit.Tags, rest...)...)
	restore := applyTestEnv(env.RepoRoot, cc.TestEnv)
	out, code, err := env.runner()(ctx, dir, "go", testArgs...)
	restore()
	if err != nil {
		res.Err = err
		res.Output = out
		return 0, false
	}
	if code != 0 {
		res.OK = false
		res.Output = coverageTestFailHeading(out) + ":\n" + out
		return 0, false
	}

	funcOut, code, err := env.runner()(ctx, dir, "go", "tool", "cover", "-func="+profile)
	if err != nil {
		res.Err = err
		res.Output = funcOut
		return 0, false
	}
	if code != 0 {
		res.OK = false
		res.Output = "go tool cover failed:\n" + funcOut
		return 0, false
	}

	measured, ok = parseCoverageTotal(funcOut)
	if !ok {
		res.OK = false
		res.Output = "could not parse coverage total from:\n" + funcOut
	}
	return measured, ok
}

// coverageTestFailHeading names why the coverage run's `go test` failed. A
// package binary that passed go test's -timeout printed a panic, and no
// assertion failed: "a test failed" would send the reader hunting for a bug
// that is not there, so it names the timeout and the packages instead.
func coverageTestFailHeading(out string) string {
	after, timedOut := timedOutAfter(out)
	if !timedOut {
		return "coverage test run failed (a test failed, not the coverage floor)"
	}
	s := "coverage test run TIMED OUT after " + after + " (no assertion failed; raise test_timeout or rerun with less load)"
	if pkgs := failedPackages(out); len(pkgs) > 0 {
		s += ": packages: " + strings.Join(pkgs, ", ")
	}
	return s
}

// timedOutAfter reports whether go test output carries the panic a package
// binary prints when it passes -timeout, and returns the duration it names.
func timedOutAfter(out string) (string, bool) {
	const marker = "panic: test timed out after "
	i := strings.Index(out, marker)
	if i < 0 {
		return "", false
	}
	rest := out[i+len(marker):]
	if j := strings.IndexAny(rest, " \n"); j >= 0 {
		rest = rest[:j]
	}
	return rest, true
}

// failedPackages returns the import paths of the `FAIL\t<pkg>\t<dur>` summary
// lines in go test output, de-duplicated in first-seen order.
func failedPackages(out string) []string {
	var pkgs []string
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(line, "FAIL\t")
		if !ok {
			continue
		}
		pkg, _, _ := strings.Cut(rest, "\t")
		pkg, _, _ = strings.Cut(strings.TrimSpace(pkg), " ")
		if pkg != "" && !seen[pkg] {
			seen[pkg] = true
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs
}

// judgeAggregate sets res from the measured total against the aggregate floor.
func judgeAggregate(res *Result, measured, floor float64, changedScoped bool) {
	switch {
	case changedScoped:
		// The aggregate floor is a WHOLE-REPO bar. On a changed-scoped subset
		// it false-fails when a package the exemptions legitimately hold below
		// the aggregate is the only one in scope, so defer it to the full
		// pre-push run. The exemption-aware per-package floor is the
		// meaningful gate for a scoped run.
		res.OK = true
		res.Output = fmt.Sprintf("coverage %.1f%% over the changed-package set (aggregate floor deferred to the full pre-push run)", measured)
	case measured >= floor:
		res.OK = true
		res.Output = fmt.Sprintf("coverage %.1f%% >= %g%% floor", measured, floor)
	default:
		res.OK = false
		res.Output = fmt.Sprintf("coverage %.1f%% < %g%% floor", measured, floor)
		res.Shortfalls = append(res.Shortfalls, CoverageShortfall{Package: AggregateCoverage, Percent: measured, Floor: floor})
	}
}

// appendPackageFloor judges every package in the profile against the
// per-package floor (exemption-aware) and appends the verdict to res.
// aggregateHid reports that a full-scope aggregate passed, so a per-package
// shortfall names the masking.
func appendPackageFloor(res *Result, profile string, cc CheckConfig, aggregateHid bool, measured float64) {
	raw, err := os.ReadFile(profile)
	if err != nil {
		res.OK = false
		res.Output += "\nper-package floor: read coverage profile: " + err.Error()
		return
	}
	below := packagesBelowFloor(string(raw), cc.PackageFloor, cc.PackageFloorExemptions)
	if len(below) == 0 {
		res.Output += fmt.Sprintf("\nevery package meets the %d%% per-package floor", cc.PackageFloor)
		return
	}
	res.OK = false
	var b strings.Builder
	fmt.Fprintf(&b, "\n%d package(s) below the %d%% per-package floor", len(below), cc.PackageFloor)
	if aggregateHid {
		// The whole point of this check: name the masking.
		fmt.Fprintf(&b, " (the %.1f%% aggregate passed and hid this)", measured)
	}
	b.WriteString(":")
	for _, p := range below {
		fmt.Fprintf(&b, "\n  %6.1f%% (min %d%%)  %s", p.Percent, p.Floor, p.Package)
		res.Shortfalls = append(res.Shortfalls, CoverageShortfall{Package: p.Package, Percent: p.Percent, Floor: float64(p.Floor)})
	}
	res.Output += b.String()
}

// packageCoverage is one package's statement coverage and the floor it was
// judged against (which differs from the global one when exempted).
type packageCoverage struct {
	Package string
	Percent float64
	Floor   int
	// Statements and Covered are the raw statement counts behind Percent.
	Statements, Covered int
	// Exempt reports that Floor came from a package_floor_exemptions entry.
	Exempt bool
}

// below reports whether the package misses its applicable floor. The epsilon
// keeps a float rounding at exactly the floor from reading as a miss.
func (p packageCoverage) below() bool {
	return p.Percent+1e-9 < float64(p.Floor)
}

// needed is the number of additional covered statements that would bring the
// package to its floor (0 when it already meets it).
func (p packageCoverage) needed() int {
	n := 0
	for n < p.Statements-p.Covered && float64(p.Covered+n)/float64(p.Statements)*100+1e-9 < float64(p.Floor) {
		n++
	}
	return n
}

// packagesBelowFloor computes STATEMENT coverage per package from a Go
// coverage profile and returns those below their applicable floor, sorted
// worst-first.
//
// Why parse the profile rather than `go tool cover -func` output: -func
// reports one row per FUNCTION, so grouping it per package means averaging
// per-function percentages — which is NOT statement coverage. A package
// holding one 3-line uncovered helper beside a 300-line fully-covered file
// averages ~50% while its real statement coverage is ~99%. The profile
// carries the statement counts needed to weight correctly, and the result
// matches what `go test -cover` reports for that package.
//
// Profile line format (after the leading `mode:` line):
//
//	import/path/file.go:startLine.startCol,endLine.endCol numStmt count
//
// Every exemption carries a reason: Load rejects a reasonless one.
func packagesBelowFloor(profile string, floor int, exemptions []PackageExemption) []packageCoverage {
	var below []packageCoverage
	for _, p := range packageCoverages(profile, floor, exemptions) {
		if p.below() {
			below = append(below, p)
		}
	}
	sort.Slice(below, func(i, j int) bool {
		if below[i].Percent != below[j].Percent {
			return below[i].Percent < below[j].Percent
		}
		return below[i].Package < below[j].Package
	})
	return below
}

// packageCoverages computes every package's statement coverage from a Go
// coverage profile and pairs it with its applicable floor (the exemption's when
// one matches, else floor), sorted by package. Packages with no statements are
// omitted: 0/0 must not read as 0%. packagesBelowFloor and the diff-coverage
// report both judge from this one computation, so they cannot disagree.
func packageCoverages(profile string, floor int, exemptions []PackageExemption) []packageCoverage {
	type counts struct{ total, covered int }
	perPkg := map[string]*counts{}

	for _, line := range strings.Split(profile, "\n") {
		pkg, numStmt, count, ok := parseProfileLine(line)
		if !ok {
			continue
		}
		c := perPkg[pkg]
		if c == nil {
			c = &counts{}
			perPkg[pkg] = c
		}
		c.total += numStmt
		if count > 0 {
			c.covered += numStmt
		}
	}

	var all []packageCoverage
	for pkg, c := range perPkg {
		if c.total == 0 {
			// No statements at all — nothing to cover, and 0/0 must not
			// read as 0%.
			continue
		}
		pc := packageCoverage{
			Package: pkg, Percent: float64(c.covered) / float64(c.total) * 100,
			Floor: floor, Statements: c.total, Covered: c.covered,
		}
		if ex, ok := matchExemption(pkg, exemptions); ok {
			pc.Floor, pc.Exempt = ex.Floor, true
		}
		all = append(all, pc)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Package < all[j].Package })
	return all
}

// parseProfileLine reads one coverage-profile block line into its package,
// statement count and execution count. ok is false for the `mode:` header, a
// blank line, a malformed line, or a location with no package directory.
func parseProfileLine(line string) (pkg string, numStmt, count int, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "mode:") {
		return "", 0, 0, false
	}
	// Split off the trailing "numStmt count", leaving the file:range.
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return "", 0, 0, false
	}
	numStmt, err := strconv.Atoi(fields[len(fields)-2])
	if err != nil {
		return "", 0, 0, false
	}
	count, err = strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		return "", 0, 0, false
	}
	// fields[0] is `import/path/file.go:start.col,end.col`. Trim at the
	// LAST colon so a path containing a colon cannot mis-split.
	loc := fields[0]
	if i := strings.LastIndex(loc, ":"); i >= 0 {
		loc = loc[:i]
	}
	pkg = path.Dir(loc)
	if pkg == "." {
		return "", 0, 0, false
	}
	return pkg, numStmt, count, true
}

// matchExemption finds the most specific exemption for a package: an exact
// match wins over a "prefix/..." match, and among prefixes the longest wins.
func matchExemption(pkg string, exemptions []PackageExemption) (PackageExemption, bool) {
	var best PackageExemption
	bestLen := -1
	for _, ex := range exemptions {
		switch {
		case ex.Package == pkg:
			return ex, true
		case strings.HasSuffix(ex.Package, "/..."):
			prefix := strings.TrimSuffix(ex.Package, "/...")
			if pkg == prefix || strings.HasPrefix(pkg, prefix+"/") {
				if len(prefix) > bestLen {
					best, bestLen = ex, len(prefix)
				}
			}
		}
	}
	return best, bestLen >= 0
}

// parseCoverageTotal extracts the aggregate percentage from the last
// `total:` line of `go tool cover -func` output. Returns (pct, true) on
// success. Uses Fields (no awk) to grab the trailing `NN.N%` token.
func parseCoverageTotal(out string) (float64, bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "total:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		tok := strings.TrimSuffix(fields[len(fields)-1], "%")
		if v, err := strconv.ParseFloat(tok, 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// runVuln runs `go mod verify` then govulncheck over the unit. FAILS if
// either command exits non-zero.
//
// By default govulncheck runs via `go tool govulncheck` (matching
// go/Makefile's `vuln` target), which requires govulncheck to be a go.mod
// tool directive. When cc.GovulncheckVersion is set, it instead runs the
// pinned module directly via `go run golang.org/x/vuln/cmd/govulncheck@<v>`
// — the path for repos that keep go.mod dependency-free (no tool directive),
// so the scan needs no go.mod entry.
func runVuln(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, cc CheckConfig) (res Result) {
	start := time.Now()
	res = Result{Name: name, Tier: tier}
	// Named return so this deferred Duration stamp reaches the RETURNED
	// value (an unnamed return copies res before the defer mutates it).
	defer func() { res.Duration = time.Since(start) }()
	dir := unitDir(env, unit)

	verifyOut, code, err := env.runner()(ctx, dir, "go", "mod", "verify")
	if err != nil {
		res.Err = err
		res.Output = verifyOut
		return res
	}
	if code != 0 {
		res.OK = false
		res.Output = "go mod verify failed:\n" + verifyOut
		return res
	}

	var vulnArgs []string
	if cc.GovulncheckVersion != "" {
		// Dependency-free path: run the pinned module directly, no go.mod
		// tool directive required.
		vulnArgs = append([]string{"run", "golang.org/x/vuln/cmd/govulncheck@" + cc.GovulncheckVersion}, goTagArgs(unit.Tags, "./...")...)
	} else {
		vulnArgs = append([]string{"tool", "govulncheck"}, goTagArgs(unit.Tags, "./...")...)
	}
	vulnOut, code, err := env.runner()(ctx, dir, "go", vulnArgs...)
	res.Output = verifyOut + vulnOut
	if err != nil {
		res.Err = err
		return res
	}
	res.OK = code == 0
	if !res.OK {
		res.leadWith(goVulnFailSummary(vulnOut))
	}
	return res
}

// runMutation is REPORT-ONLY: it runs go-mutesting for signal but NEVER
// fails the gate. Whatever the tool reports — surviving mutants, a
// non-zero exit, even a run that couldn't start — the check returns
// Result{OK: true}. Mutation testing surfaces test-net gaps to a human;
// it is not a pass/fail contract.
//
// go-mutesting has no native build-tag support, so the run is driven through
// a scripts/go-mutesting-exec.sh wrapper in the gated repo, which adds
// `-tags $MUTEST_GO_TAGS` to its `go test` when that is set. The Runner has
// no env channel, so the unit's gate.yml tags ride in through env(1) as
// MUTEST_GO_TAGS (empty for an untagged unit). The tool mutates files IN
// PLACE under the unit dir and re-runs the suite once per mutant, so it is
// slow and on-demand: keep it `enabled: false` in gate.yml and turn it on
// deliberately. If the binary is absent the check SKIPs: it is report-only,
// so a skip cannot hide a failure.
func runMutation(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, cc CheckConfig) Result {
	start := time.Now()
	bin, found := env.lookup("go-mutesting")
	if !found {
		return Result{
			Name: name, Tier: tier, Duration: time.Since(start),
			OK: true, Skipped: true,
			Output: "go-mutesting not installed — skipping mutation report (install: make -C go mutest-install)",
		}
	}

	if cc.Scope == "" {
		// No scope configured: SKIP rather than mutate an arbitrary package.
		// The default was once a specific package path baked into a
		// stack-agnostic tool, wrong for every other repo that enables mutation
		// without a scope. Report-only is preserved (OK stays true), so a
		// missing setting surfaces as a loud
		// skip naming the setting instead of a gate failure or a run against a
		// package this repo does not have.
		return Result{
			Name: name, Tier: tier, Duration: time.Since(start),
			OK: true, Skipped: true,
			Output: "mutation check enabled but no scope set — set checks.mutation.scope in gate.yml (the package go-mutesting should mutate); skipping report",
		}
	}
	// scope may name more than one package, space-separated (an allowlist —
	// mutation is too slow to run tree-wide, so a repo names the few packages
	// where a wrong-but-not-crashing result is the real risk). go-mutesting
	// takes several positional package args, so split scope into one arg each.
	scopeArgs := strings.Fields(cc.Scope)
	execScript := filepath.Join(env.RepoRoot, "scripts", "go-mutesting-exec.sh")
	args := append([]string{"MUTEST_GO_TAGS=" + unit.Tags, bin, "--exec=" + execScript, "--exec-timeout=180"}, scopeArgs...)
	out, code, err := env.runner()(ctx, unitDir(env, unit), "env", args...)

	res := Result{
		Name: name, Tier: tier, Duration: time.Since(start),
		OK:     true, // report-only: NEVER fails the gate.
		Report: true, // Output is the report; surface it even though OK.
	}
	switch {
	case err != nil:
		// Couldn't even start the tool — capture it, but still OK.
		res.Output = fmt.Sprintf("mutation report (could not run go-mutesting, reporting only): %v\n%s", err, out)
	case code != 0:
		// go-mutesting exits non-zero when mutants survive — that's
		// signal for a human, NOT a gate failure.
		res.Output = fmt.Sprintf("mutation report (go-mutesting exit %d — report-only, surviving mutants are advisory):\n%s", code, out)
	default:
		res.Output = "mutation report (go-mutesting: no surviving mutants):\n" + out
	}
	return res
}
