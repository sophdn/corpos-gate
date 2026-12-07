package gate

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v3"
)

// Config is the parsed gate.yml — the stack-agnostic description of what
// the gate should run for a repository.
type Config struct {
	Stack  string                 `yaml:"stack"`
	Units  []Unit                 `yaml:"units"`
	Checks map[string]CheckConfig `yaml:"checks"`
	Custom []Custom               `yaml:"custom"`
	Rules  []Rule                 `yaml:"rules,omitempty"`
	// Scan configures the on-demand `corpos-gate scan` report. It is not a
	// gate tier: nothing in it runs on commit or push.
	Scan *ScanConfig `yaml:"scan,omitempty"`
}

// ScanConfig configures `corpos-gate scan`, the on-demand optimization
// report. The repo list lives here rather than in the binary so the public
// corpos-gate carries no private paths.
type ScanConfig struct {
	// Repos are the repositories to scan, relative to this repo's root. Empty
	// means this repo alone.
	Repos []string `yaml:"repos,omitempty"`
	// JscpdVersion pins the host-installed jscpd; the scan refuses to run a
	// different version.
	JscpdVersion string `yaml:"jscpd_version,omitempty"`
	// GocognitVersion pins github.com/uudashr/gocognit, run via `go run`.
	GocognitVersion string `yaml:"gocognit_version,omitempty"`
	// Ignore lists repo-relative globs left out of duplication and hotspot
	// ranking, e.g. a deliberate mirror of another repo's code.
	Ignore []string `yaml:"ignore,omitempty"`
	// ChurnMonths is the commit-count window for the hotspot score (default 12).
	ChurnMonths int `yaml:"churn_months,omitempty"`
	// Top is how many findings and hotspots the report keeps (default 50).
	Top int `yaml:"top,omitempty"`
}

// Rule is a declarative text-pattern invariant: a named regex matched against a
// path scope with a must-match / must-not-match sense. It lets a repo state an
// architectural invariant (e.g. "no .go file may import C") as DATA in gate.yml
// rather than another one-off bash guard — and it travels to any project it
// gates. Deliberately text-only: no AST, no semgrep/ast-grep dependency. A rule
// that genuinely needs syntax matching is the signal to reconsider, recorded as
// such rather than worked around.
type Rule struct {
	Name    string `yaml:"name"`
	Pattern string `yaml:"pattern"`
	// Paths are globs selecting the files in scope ("dir/**" for a subtree,
	// else filepath.Match). Empty → every file in the scope.
	Paths []string `yaml:"paths,omitempty"`
	// Sense is "must_match" (the pattern must appear somewhere in scope) or
	// "must_not_match" (the pattern must appear nowhere in scope).
	Sense string `yaml:"sense"`
	// Scope is "tree" (all tracked files, the default) or "diff" (only files
	// staged in this commit).
	Scope   string `yaml:"scope,omitempty"`
	Message string `yaml:"message"`
	Tier    string `yaml:"tier"`
}

// Unit is one build unit within the repo — a module directory plus its
// build tags. The go adapter runs its checks inside Dir.
type Unit struct {
	Dir  string `yaml:"dir"`
	Tags string `yaml:"tags,omitempty"`
	// Tsconfig lists the tsconfig files the TS-stack `static` (typecheck)
	// check runs `tsc -p <cfg> --noEmit` against, one per entry. Empty →
	// a single bare `tsc --noEmit`. Only meaningful for the ts adapter.
	Tsconfig []string `yaml:"tsconfig,omitempty"`
}

// PackageExemption documents one package permitted below the per-package
// coverage floor. Package is matched against the import path as it appears
// in the coverage profile, either exactly or as a path prefix ending in
// "/..." (e.g. "internal/generated/..."). Reason is REQUIRED — see
// CheckConfig.PackageFloorExemptions.
type PackageExemption struct {
	Package string `yaml:"package"`
	Floor   int    `yaml:"floor"`
	Reason  string `yaml:"reason"`
}

// CheckConfig is the per-check toggle block. Floor and Scope are only
// meaningful for the coverage check. Race is meaningful for the coverage
// and test checks (it enables the data-race detector).
type CheckConfig struct {
	Enabled bool   `yaml:"enabled"`
	Tier    string `yaml:"tier"`
	Floor   int    `yaml:"floor,omitempty"`
	Scope   string `yaml:"scope,omitempty"`
	// PackageFloor, when > 0, additionally requires EVERY package in scope
	// to meet this percentage on its own. Floor alone is an AGGREGATE over
	// the scope, so a package can erode arbitrarily low while the total
	// stays above the bar: a package can lose its tests in a refactor and
	// fall to nothing while the aggregate never goes red. That is the blind
	// spot this closes. Zero (absent) → aggregate-only, the prior behavior.
	PackageFloor int `yaml:"package_floor,omitempty"`
	// PackageFloorExemptions carves out packages that legitimately sit
	// below PackageFloor (thin wrappers, generated code). Each entry must
	// state a floor AND a reason: an unexplained lower number is exactly
	// the silent erosion this check exists to surface, so a reasonless
	// exemption is a config error rather than a quiet pass.
	PackageFloorExemptions []PackageExemption `yaml:"package_floor_exemptions,omitempty"`
	// Race enables `go test -race` for the coverage/test checks. It
	// roughly DOUBLES suite runtime (the race detector instruments every
	// memory access), so it is opt-in per gate.yml rather than on by
	// default. Go runs `-race -coverprofile` together in a single pass,
	// so enabling it on the coverage check adds race detection without a
	// second suite run.
	Race bool `yaml:"race,omitempty"`
	// ChangedScope, on the Go coverage check, narrows a PRE-COMMIT run to the
	// changed Go packages plus their dependents (see affectedGoPackages) instead
	// of the full configured scope. At pre-push/ci the check runs the full scope
	// unchanged, so the whole-repo floor still gates every landing. It keeps the
	// per-commit gate proportional to the edit: a one-package change no longer
	// pays the full suite. On a changed-scoped run the AGGREGATE floor is
	// deferred to the full pre-push run (a subset aggregate false-fails when an
	// exemption-held package is the only one in scope); the exemption-aware
	// per-package floor still applies to the affected set. Off (absent) → the
	// prior full-scope behavior at every tier.
	ChangedScope bool `yaml:"changed_scope,omitempty"`
	// AlwaysInclude, on a changed_scope coverage check, names packages every
	// scoped PRE-COMMIT run also covers, whatever changed: repo-wide guard
	// tests (source scanners) that live in one package but check every Go
	// file, and would otherwise run only once the full pre-push run reaches
	// them. A run with no Go change still skips.
	AlwaysInclude []string `yaml:"always_include,omitempty"`
	// TestTimeout, on the Go coverage check, is passed to the coverage run as
	// `go test -timeout=<v>` (a Go duration such as "30m"). go test's default is
	// 10m per package binary, and a large package under concurrent machine load
	// can pass that with no test failing. Absent → go test's default.
	TestTimeout string `yaml:"test_timeout,omitempty"`
	// TestEnv, on the Go coverage check, sets environment variables for the
	// coverage run, each only when the gate's own environment leaves it unset
	// (a wrapper that exports it wins). "{root}" in a value expands to the repo
	// root. It exists so a direct `corpos-gate run` matches a wrapper that
	// exports a variable the tests read: go test's cache does not recheck
	// files outside the module root, so a test that finds a library there by
	// walking up replays a result cached while it was missing, and only an
	// env var the test reads joins the cache key. The names join the verdict
	// cache key too (EnvInputs).
	TestEnv map[string]string `yaml:"test_env,omitempty"`
	// Thresholds carries the per-metric coverage floors for the TS-stack
	// coverage check — keys are the four vitest/jest metrics (statements,
	// branches, functions, lines), values are minimum percentages. A
	// metric with no entry here is not gated. The Go coverage check
	// ignores this and uses the scalar Floor instead.
	Thresholds map[string]float64 `yaml:"thresholds,omitempty"`
	// Runner selects the TS coverage test runner: "vitest" (the default
	// when empty) or "jest". Both emit the same istanbul-shaped
	// coverage-summary.json, so only the command differs. Ignored by the
	// Go adapter.
	Runner string `yaml:"runner,omitempty"`
	// GovulncheckVersion, when set on the Go vuln check, makes it run
	// govulncheck via `go run golang.org/x/vuln/cmd/govulncheck@<version>`
	// instead of `go tool govulncheck`. Use it for repos that keep go.mod
	// dependency-free (no govulncheck tool directive) — the go-run path
	// needs no go.mod entry. Empty → the default `go tool govulncheck`.
	GovulncheckVersion string `yaml:"govulncheck_version,omitempty"`
	// GolangciVersion, when set on the Go lint check, makes it run
	// golangci-lint via `go run github.com/golangci/golangci-lint[/vN]/cmd/golangci-lint@<version>`
	// instead of the binary on PATH, so the linter always matches the
	// repo's config. Empty → the PATH binary, and a missing binary fails.
	GolangciVersion string `yaml:"golangci_version,omitempty"`
	// DeadcodeVersion pins golang.org/x/tools/cmd/deadcode for the Go deadcode
	// check, run via `go run`. Required when the check is enabled.
	DeadcodeVersion string `yaml:"deadcode_version,omitempty"`
	// NilawayVersion pins go.uber.org/nilaway/cmd/nilaway for the Go nilaway
	// check, run via `go run`. Required when the check is enabled.
	NilawayVersion string `yaml:"nilaway_version,omitempty"`
	// Exemptions, on the deadcode and nilaway checks, lists unit-relative paths
	// the check sets aside, each with the reason it is set aside. deadcode drops
	// findings under a package path, or in one file when the path ends in .go;
	// nilaway excludes the package from analysis (package paths only).
	// A reasonless exemption is a config error: an unexplained carve-out is the
	// silent erosion the check exists to stop.
	Exemptions []PathExemption `yaml:"exemptions,omitempty"`
	// ReportOnly, on the nilaway check, surfaces findings as a report without
	// failing the gate (the landing mode while existing findings are fixed).
	ReportOnly bool `yaml:"report_only,omitempty"`
	// Denylist, on the `secrets` check, names the repo-local file of
	// project-specific PII regexes (one per line, `#` comments ignored) scanned
	// in addition to the always-on secret patterns. Empty → the default
	// ".pii-denylist"; a repo without that file runs secrets-only, which is the
	// documented default posture.
	Denylist string `yaml:"denylist,omitempty"`
	// Exclude, on the `shell` check, lists glob patterns for tracked shell
	// files to skip (e.g. deliberately-broken benchmark fixture scripts). A
	// pattern ending in "/**" excludes a whole subtree; others are matched with
	// filepath.Match. Empty → every tracked *.sh file is linted.
	Exclude []string `yaml:"exclude,omitempty"`
}

// PathExemption is one path a deadcode or nilaway check sets aside, with the
// reason. Path is relative to the unit dir (e.g. "internal/fs").
type PathExemption struct {
	Path   string `yaml:"path"`
	Reason string `yaml:"reason"`
}

// Custom is a repo-specific escape-hatch check: an arbitrary shell
// command run in the repo root, failing on non-zero exit.
type Custom struct {
	Name string `yaml:"name"`
	Cmd  string `yaml:"cmd"`
	Tier string `yaml:"tier"`
	// Env names the environment variables the command's verdict depends on
	// (e.g. the path of a sibling checkout the check reads). Their values join
	// the verdict cache key, so a change in one is a new input: it is never
	// served a cached pass from the old value, and a fail-then-pass across the
	// change is not reported as a flake.
	Env []string `yaml:"env,omitempty"`
}

// envNameRE is a POSIX environment variable name.
var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// EnvInputs returns the sorted, de-duplicated union of the env vars every
// custom check declares as an input and every check's test_env names (an
// exported value overrides test_env's, so it decides the verdict too). It is
// never nil.
func (c *Config) EnvInputs() []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, cu := range c.Custom {
		for _, name := range cu.Env {
			add(name)
		}
	}
	for _, cc := range c.Checks {
		for name := range cc.TestEnv {
			add(name)
		}
	}
	sort.Strings(out)
	return out
}

// knownStacks and knownChecks bound the config's vocabulary. `go`, `ts`,
// and `py` have adapters (GoChecks / TSChecks / PyChecks); `shell` parses
// but is custom-only (no adapter checks).
//
// knownChecks is DERIVED from the adapters' check-order slices plus the
// stack-agnostic gitCheckOrder, so a check an adapter builds is always
// declarable: the list cannot drift from what actually runs. A name valid on
// one stack parses on every stack; an adapter that does not implement a name
// it lists (ts/py `race`, `goleak`) SKIPs it with a reason.
var (
	knownStacks = map[string]bool{"go": true, "ts": true, "shell": true, "py": true}
	knownChecks = unionNames(goCheckOrder, tsCheckOrder, pyCheckOrder, gitCheckOrder)
	// coverageMetrics bounds the keys allowed in a coverage check's
	// `thresholds:` map — the four istanbul/vitest/jest metrics.
	coverageMetrics = map[string]bool{
		"statements": true, "branches": true, "functions": true, "lines": true,
	}
	// coverageRunners bounds the TS coverage `runner:` values.
	coverageRunners = map[string]bool{"vitest": true, "jest": true}
)

// unionNames returns the set of every name in the given lists.
func unionNames(lists ...[]string) map[string]bool {
	out := map[string]bool{}
	for _, l := range lists {
		for _, n := range l {
			out[n] = true
		}
	}
	return out
}

// Load reads and validates gate.yml at path. Parsing is strict: unknown
// keys are an error (KnownFields). Validation enforces a known stack, at
// least one unit, known check names, and valid tiers on every check and
// custom entry.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read gate config %s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse gate config %s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("invalid gate config %s: %w", path, err)
	}
	return &cfg, nil
}

func (c *Config) validate() error {
	if err := c.Scan.validate(); err != nil {
		return err
	}
	if !knownStacks[c.Stack] {
		return fmt.Errorf("unknown stack %q (want go, ts, py, or shell)", c.Stack)
	}
	if len(c.Units) == 0 {
		return fmt.Errorf("at least one unit is required")
	}
	for i, u := range c.Units {
		if u.Dir == "" {
			return fmt.Errorf("unit %d: dir is required", i)
		}
	}
	// Sorted, so a config with several errors always reports the same one.
	names := make([]string, 0, len(c.Checks))
	for name := range c.Checks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := validateCheck(c.Stack, name, c.Checks[name]); err != nil {
			return err
		}
	}
	for i, cu := range c.Custom {
		if err := validateCustom(i, cu); err != nil {
			return err
		}
	}
	for i, r := range c.Rules {
		if err := validateRule(i, r); err != nil {
			return err
		}
	}
	return nil
}

// validateCheck validates one checks: entry: a known name, a valid tier, only
// the per-check keys that check reads on this stack, and the per-field rules.
func validateCheck(stack, name string, cc CheckConfig) error {
	if !knownChecks[name] {
		return fmt.Errorf("unknown check %q", name)
	}
	if _, err := ParseTier(cc.Tier); err != nil {
		return fmt.Errorf("check %q: %w", name, err)
	}
	if err := validateCheckFields(stack, name, cc); err != nil {
		return err
	}
	for metric := range cc.Thresholds {
		if !coverageMetrics[metric] {
			return fmt.Errorf("check %q: unknown coverage metric %q in thresholds (want statements, branches, functions, or lines)", name, metric)
		}
	}
	if cc.Runner != "" && !coverageRunners[cc.Runner] {
		return fmt.Errorf("check %q: unknown coverage runner %q (want vitest or jest)", name, cc.Runner)
	}
	if err := validateCoverageRun(name, cc); err != nil {
		return err
	}
	return validateAnalysisCheck(name, cc)
}

// checkConfigField is one per-check CheckConfig key (every key but enabled and
// tier) with a test for whether a gate.yml set it.
type checkConfigField struct {
	key string
	set func(CheckConfig) bool
}

// checkConfigFields lists every per-check key. A test pins it to the
// CheckConfig yaml tags so a new field cannot skip the read-table check.
var checkConfigFields = []checkConfigField{
	{"floor", func(cc CheckConfig) bool { return cc.Floor != 0 }},
	{"scope", func(cc CheckConfig) bool { return cc.Scope != "" }},
	{"package_floor", func(cc CheckConfig) bool { return cc.PackageFloor != 0 }},
	{"package_floor_exemptions", func(cc CheckConfig) bool { return len(cc.PackageFloorExemptions) > 0 }},
	{"race", func(cc CheckConfig) bool { return cc.Race }},
	{"changed_scope", func(cc CheckConfig) bool { return cc.ChangedScope }},
	{"always_include", func(cc CheckConfig) bool { return len(cc.AlwaysInclude) > 0 }},
	{"test_timeout", func(cc CheckConfig) bool { return cc.TestTimeout != "" }},
	{"test_env", func(cc CheckConfig) bool { return len(cc.TestEnv) > 0 }},
	{"thresholds", func(cc CheckConfig) bool { return len(cc.Thresholds) > 0 }},
	{"runner", func(cc CheckConfig) bool { return cc.Runner != "" }},
	{"govulncheck_version", func(cc CheckConfig) bool { return cc.GovulncheckVersion != "" }},
	{"golangci_version", func(cc CheckConfig) bool { return cc.GolangciVersion != "" }},
	{"deadcode_version", func(cc CheckConfig) bool { return cc.DeadcodeVersion != "" }},
	{"nilaway_version", func(cc CheckConfig) bool { return cc.NilawayVersion != "" }},
	{"exemptions", func(cc CheckConfig) bool { return len(cc.Exemptions) > 0 }},
	{"report_only", func(cc CheckConfig) bool { return cc.ReportOnly }},
	{"denylist", func(cc CheckConfig) bool { return cc.Denylist != "" }},
	{"exclude", func(cc CheckConfig) bool { return len(cc.Exclude) > 0 }},
}

// checkReads names, per stack and check, the per-check keys that check's
// implementation reads (runLint, runCoverage, runTSCoverage, ...). A check
// absent from its stack's table reads only enabled and tier. Keep it in step
// with the adapters: a key set on a check that does not read it is rejected
// at Load, because it would otherwise load and silently do nothing.
var checkReads = map[string]map[string][]string{
	"go": {
		"lint":     {"golangci_version"},
		"deadcode": {"deadcode_version", "exemptions"},
		"nilaway":  {"nilaway_version", "exemptions", "report_only"},
		"test":     {"race"},
		"coverage": {"floor", "scope", "package_floor", "package_floor_exemptions", "race", "changed_scope", "always_include", "test_timeout", "test_env"},
		"vuln":     {"govulncheck_version"},
		"mutation": {"scope"},
	},
	"ts": {
		"coverage": {"runner", "thresholds"},
	},
	"py": {
		"coverage": {"floor", "scope"},
	},
}

// gitCheckReads is checkReads for the stack-agnostic GitChecks, which run on
// every stack.
var gitCheckReads = map[string][]string{
	"secrets": {"denylist"},
	"shell":   {"exclude"},
}

// validateCheckFields rejects any per-check key the named check does not read
// on this stack.
func validateCheckFields(stack, name string, cc CheckConfig) error {
	reads := checkReads[stack][name]
	if r, ok := gitCheckReads[name]; ok {
		reads = r
	}
	for _, f := range checkConfigFields {
		if f.set(cc) && !slices.Contains(reads, f.key) {
			what := "only enabled and tier"
			if len(reads) > 0 {
				what = "enabled, tier, " + strings.Join(reads, ", ")
			}
			return fmt.Errorf("check %q: %s is not read by the %s check on the %s stack (it reads %s)", name, f.key, name, stack, what)
		}
	}
	return nil
}

// validateCoverageRun checks the Go coverage run's keys: test_timeout parses
// as a positive Go duration, every test_env key is a variable name, and every
// package-floor exemption states a reason (an unexplained lower floor is the
// silent erosion the per-package floor exists to surface).
func validateCoverageRun(name string, cc CheckConfig) error {
	if cc.TestTimeout != "" {
		if d, err := time.ParseDuration(cc.TestTimeout); err != nil || d <= 0 {
			return fmt.Errorf("check %q: test_timeout %q is not a positive Go duration (want e.g. 30m)", name, cc.TestTimeout)
		}
	}
	for envName := range cc.TestEnv {
		if !envNameRE.MatchString(envName) {
			return fmt.Errorf("check %q: test_env %q is not a variable name", name, envName)
		}
	}
	for _, ex := range cc.PackageFloorExemptions {
		if strings.TrimSpace(ex.Reason) == "" {
			return fmt.Errorf("check %q: package_floor_exemptions entry for %q has no reason — an unexplained lower floor is the silent erosion this check exists to surface", name, ex.Package)
		}
	}
	return nil
}

// validateAnalysisCheck requires an enabled deadcode or nilaway check to pin its
// tool version, and every exemption to name a path and a reason. nilaway
// excludes whole packages, so a file exemption on it is an error.
func validateAnalysisCheck(name string, cc CheckConfig) error {
	pins := map[string]struct{ field, value string }{
		"deadcode": {"deadcode_version", cc.DeadcodeVersion},
		"nilaway":  {"nilaway_version", cc.NilawayVersion},
	}
	if pin, ok := pins[name]; ok && cc.Enabled && pin.value == "" {
		return fmt.Errorf("check %q: %s is required (the tool runs pinned via go run)", name, pin.field)
	}
	for i, ex := range cc.Exemptions {
		if strings.TrimSpace(ex.Path) == "" {
			return fmt.Errorf("check %q: exemption %d needs a path", name, i)
		}
		if strings.TrimSpace(ex.Reason) == "" {
			return fmt.Errorf("check %q: exemption %q needs a reason", name, ex.Path)
		}
		if name == "nilaway" && strings.HasSuffix(ex.Path, ".go") {
			return fmt.Errorf("check %q: exemption %q names a file; nilaway exempts whole packages, so give the package path", name, ex.Path)
		}
	}
	return nil
}

// validateCustom checks the i-th custom check's name, command and tier.
func validateCustom(i int, cu Custom) error {
	if cu.Name == "" {
		return fmt.Errorf("custom %d: name is required", i)
	}
	if cu.Cmd == "" {
		return fmt.Errorf("custom %q: cmd is required", cu.Name)
	}
	if _, err := ParseTier(cu.Tier); err != nil {
		return fmt.Errorf("custom %q: %w", cu.Name, err)
	}
	for _, name := range cu.Env {
		if !envNameRE.MatchString(name) {
			return fmt.Errorf("custom %q: env %q is not a variable name", cu.Name, name)
		}
	}
	return nil
}

// validateRule checks the i-th rule: name, a compilable pattern, sense, scope,
// message and tier.
func validateRule(i int, r Rule) error {
	if r.Name == "" {
		return fmt.Errorf("rule %d: name is required", i)
	}
	if r.Pattern == "" {
		return fmt.Errorf("rule %q: pattern is required", r.Name)
	}
	if _, err := regexp.Compile(r.Pattern); err != nil {
		return fmt.Errorf("rule %q: invalid pattern: %w", r.Name, err)
	}
	if r.Sense != "must_match" && r.Sense != "must_not_match" {
		return fmt.Errorf("rule %q: sense must be must_match or must_not_match", r.Name)
	}
	if r.Scope != "" && r.Scope != "tree" && r.Scope != "diff" {
		return fmt.Errorf("rule %q: scope must be tree or diff", r.Name)
	}
	if r.Message == "" {
		return fmt.Errorf("rule %q: message is required", r.Name)
	}
	if _, err := ParseTier(r.Tier); err != nil {
		return fmt.Errorf("rule %q: %w", r.Name, err)
	}
	return nil
}

// validate rejects scan settings that cannot mean anything. A nil block is
// valid: scan is optional.
func (s *ScanConfig) validate() error {
	if s == nil {
		return nil
	}
	if s.Top < 0 {
		return fmt.Errorf("scan: top must not be negative (got %d)", s.Top)
	}
	if s.ChurnMonths < 0 {
		return fmt.Errorf("scan: churn_months must not be negative (got %d)", s.ChurnMonths)
	}
	for i, r := range s.Repos {
		if r == "" {
			return fmt.Errorf("scan: repos[%d] is empty", i)
		}
	}
	return nil
}
