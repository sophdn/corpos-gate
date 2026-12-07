package gate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DiffCoverageReport is the result of `corpos-gate coverage`: for every Go
// unit, the coverage of each package a branch's changes affect, judged against
// the same per-package floor and exemptions the coverage check uses, plus the
// uncovered statements that sit on lines the branch changed.
//
// It exists so an author near the floor can see the margin and the exact
// uncovered lines in one run, instead of looping on "run coverage, guess the
// uncovered lines, add tests, re-run".
type DiffCoverageReport struct {
	// Base is the ref the changes are measured against, and MergeBase the
	// commit `git merge-base <Base> HEAD` resolved to.
	Base, MergeBase string
	Units           []UnitDiffCoverage
}

// UnitDiffCoverage is one Go unit's slice of the report.
type UnitDiffCoverage struct {
	Dir string
	// Note explains a unit with nothing to report (no Go change, coverage
	// disabled). Empty when Packages is populated.
	Note      string
	Packages  []PackageMargin
	Uncovered []UncoveredRange
}

// PackageMargin is one affected package's coverage against its floor.
type PackageMargin struct {
	Package string
	// Changed is true for a package the branch edited directly, false for a
	// dependent that is in scope only because it imports a changed package.
	Changed    bool
	Percent    float64
	Floor      int
	Exempt     bool
	Statements int
	Covered    int
	// Needed is how many more statements must be covered to reach Floor.
	Needed int
}

// Margin is Percent minus Floor: negative means below the floor.
func (m PackageMargin) Margin() float64 { return m.Percent - float64(m.Floor) }

// UncoveredRange is a run of uncovered statements in a changed file whose
// lines overlap the branch's changes. File is repo-root relative.
type UncoveredRange struct {
	File       string
	Start, End int
	Statements int
}

// OK reports whether every affected package meets its floor. Uncovered changed
// lines alone do not fail the report: the floor is the gate's contract.
func (r *DiffCoverageReport) OK() bool {
	for _, u := range r.Units {
		for _, p := range u.Packages {
			if p.Needed > 0 {
				return false
			}
		}
	}
	return true
}

// Write renders the report for a terminal.
func (r *DiffCoverageReport) Write(w io.Writer) {
	fmt.Fprintf(w, "corpos-gate coverage — changes vs %s (merge-base %s)\n", r.Base, shortSHA(r.MergeBase))
	for _, u := range r.Units {
		fmt.Fprintf(w, "\nunit %s\n", u.Dir)
		if u.Note != "" {
			fmt.Fprintf(w, "  %s\n", u.Note)
			continue
		}
		fmt.Fprintf(w, "  %7s  %5s  %7s  %-7s  %s\n", "cover", "floor", "margin", "needed", "package")
		for _, p := range u.Packages {
			floor := strconv.Itoa(p.Floor)
			if p.Exempt {
				floor += "*"
			}
			needed := "-"
			if p.Needed > 0 {
				needed = fmt.Sprintf("+%d", p.Needed)
			}
			kind := ""
			if !p.Changed {
				kind = "  (dependent)"
			}
			fmt.Fprintf(w, "  %6.2f%%  %5s  %+6.2f  %-7s  %s%s\n", p.Percent, floor, p.Margin(), needed, p.Package, kind)
		}
		fmt.Fprintln(w, "  (* = floor from a package_floor_exemptions entry; needed = more covered statements to reach the floor)")
		if len(u.Uncovered) == 0 {
			fmt.Fprintln(w, "  uncovered statements on changed lines: none")
			continue
		}
		fmt.Fprintf(w, "  uncovered statements on changed lines (%d range(s)):\n", len(u.Uncovered))
		for _, rg := range u.Uncovered {
			loc := fmt.Sprintf("%s:%d", rg.File, rg.Start)
			if rg.End != rg.Start {
				loc += fmt.Sprintf("-%d", rg.End)
			}
			fmt.Fprintf(w, "    %s  (%d stmt)\n", loc, rg.Statements)
		}
	}
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// DiffCoverage builds the report for every Go unit in cfg, measuring changes
// (committed, staged, unstaged and untracked) against base. It reuses the
// coverage check's machinery: the affected-package scope (changed packages plus
// dependents), the cover-profile run, and the per-package floor computation.
func DiffCoverage(ctx context.Context, cfg *Config, env RunEnv, base string) (*DiffCoverageReport, error) {
	if cfg.Stack != "go" {
		return nil, fmt.Errorf("corpos-gate coverage supports stack go only (this gate.yml is stack %q)", cfg.Stack)
	}
	run := env.runner()
	mbOut, code, err := run(ctx, env.RepoRoot, "git", "merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("git merge-base %s HEAD failed: %s", base, strings.TrimSpace(mbOut))
	}
	rep := &DiffCoverageReport{Base: base, MergeBase: strings.TrimSpace(mbOut)}

	files, untracked, err := filesChangedSince(ctx, env, rep.MergeBase)
	if err != nil {
		return nil, err
	}
	cc := cfg.Checks["coverage"]
	for _, unit := range cfg.Units {
		u, err := unitDiffCoverage(ctx, env, unit, cc, rep.MergeBase, files, untracked)
		if err != nil {
			return nil, fmt.Errorf("unit %s: %w", unit.Dir, err)
		}
		rep.Units = append(rep.Units, u)
	}
	return rep, nil
}

// filesChangedSince lists repo-root-relative paths that differ from mergeBase
// in the working tree (committed + staged + unstaged), plus untracked files
// (which git diff does not see) as a set.
func filesChangedSince(ctx context.Context, env RunEnv, mergeBase string) ([]string, map[string]bool, error) {
	run := env.runner()
	diffOut, code, err := run(ctx, env.RepoRoot, "git", "diff", "--name-only", mergeBase)
	if err != nil {
		return nil, nil, err
	}
	if code != 0 {
		return nil, nil, fmt.Errorf("git diff --name-only %s failed: %s", mergeBase, strings.TrimSpace(diffOut))
	}
	newOut, code, err := run(ctx, env.RepoRoot, "git", "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, nil, err
	}
	if code != 0 {
		return nil, nil, fmt.Errorf("git ls-files --others failed: %s", strings.TrimSpace(newOut))
	}
	files := splitLines(diffOut)
	untracked := map[string]bool{}
	for _, f := range splitLines(newOut) {
		untracked[f] = true
		files = append(files, f)
	}
	return files, untracked, nil
}

func unitDiffCoverage(ctx context.Context, env RunEnv, unit Unit, cc CheckConfig, mergeBase string, files []string, untracked map[string]bool) (UnitDiffCoverage, error) {
	u := UnitDiffCoverage{Dir: unit.Dir}
	if !cc.Enabled {
		u.Note = "coverage check disabled in gate.yml — nothing to measure"
		return u, nil
	}
	affected, changed, err := affectedFromPatterns(ctx, env, unit, goPackagePatterns(files, unit))
	if err != nil {
		return u, err
	}
	if len(affected) == 0 {
		u.Note = "no changed Go package — nothing to measure"
		return u, nil
	}

	tmp, err := os.CreateTemp("", "corpos-gate-diffcover-*.out")
	if err != nil {
		return u, fmt.Errorf("create coverage temp file: %w", err)
	}
	profilePath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(profilePath) }()

	var res Result
	if _, ok := runCoverProfile(ctx, env, unit, CheckConfig{}, affected, profilePath, &res); !ok {
		if res.Err != nil {
			return u, res.Err
		}
		return u, errors.New(res.Output)
	}
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		return u, fmt.Errorf("read coverage profile: %w", err)
	}
	profile := string(raw)

	floor := cc.PackageFloor
	if floor <= 0 {
		floor = cc.Floor
	}
	for _, p := range packageCoverages(profile, floor, cc.PackageFloorExemptions) {
		u.Packages = append(u.Packages, PackageMargin{
			Package: p.Package, Changed: changed[p.Package], Percent: p.Percent,
			Floor: p.Floor, Exempt: p.Exempt, Statements: p.Statements,
			Covered: p.Covered, Needed: p.needed(),
		})
	}

	module, err := modulePath(filepath.Join(unitDir(env, unit), "go.mod"))
	if err != nil {
		return u, err
	}
	lines, err := changedLines(ctx, env, unit, mergeBase, files, untracked)
	if err != nil {
		return u, err
	}
	u.Uncovered = uncoveredOnChangedLines(profile, module, unitPrefix(unit), lines)
	return u, nil
}

// modulePath reads the `module` directive from a go.mod file.
func modulePath(goMod string) (string, error) {
	raw, err := os.ReadFile(goMod)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", goMod, err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`), nil
		}
	}
	return "", fmt.Errorf("%s has no module directive", goMod)
}

// lineSet is the set of changed line numbers in one file. all marks a file
// that is new in its entirety (untracked), so every line counts as changed.
type lineSet struct {
	all   bool
	lines map[int]bool
}

func (s lineSet) overlaps(start, end int) bool {
	if s.all {
		return true
	}
	for l := start; l <= end; l++ {
		if s.lines[l] {
			return true
		}
	}
	return false
}

// changedLines maps each changed non-test .go file under unit to the lines
// that differ from mergeBase, from a zero-context diff's hunk headers.
func changedLines(ctx context.Context, env RunEnv, unit Unit, mergeBase string, files []string, untracked map[string]bool) (map[string]lineSet, error) {
	prefix := unitPrefix(unit)
	out := map[string]lineSet{}
	var tracked []string
	for _, f := range files {
		if !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") || !strings.HasPrefix(f, prefix) {
			continue
		}
		if untracked[f] {
			out[f] = lineSet{all: true}
			continue
		}
		tracked = append(tracked, f)
	}
	if len(tracked) == 0 {
		return out, nil
	}
	args := append([]string{"diff", "-U0", "--no-color", mergeBase, "--"}, tracked...)
	diff, code, err := env.runner()(ctx, env.RepoRoot, "git", args...)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("git diff -U0 failed: %s", strings.TrimSpace(diff))
	}
	for f, ls := range parseDiffHunks(diff) {
		out[f] = ls
	}
	return out, nil
}

// parseDiffHunks reads `git diff -U0` output and returns, per new-side file
// path, the new-side line numbers each hunk adds or modifies. A pure-deletion
// hunk (+c,0) contributes no lines.
func parseDiffHunks(diff string) map[string]lineSet {
	out := map[string]lineSet{}
	var cur string
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "+++ "):
			cur = ""
			if name, ok := strings.CutPrefix(line, "+++ b/"); ok {
				cur = name
				if _, seen := out[cur]; !seen {
					out[cur] = lineSet{lines: map[int]bool{}}
				}
			}
		case strings.HasPrefix(line, "@@ ") && cur != "":
			start, count, ok := parseHunkNewRange(line)
			if !ok {
				continue
			}
			for l := start; l < start+count; l++ {
				out[cur].lines[l] = true
			}
		}
	}
	return out
}

// parseHunkNewRange extracts the new-side "+start[,count]" from a hunk header
// like "@@ -10,2 +12,3 @@ func x()". count defaults to 1.
func parseHunkNewRange(header string) (start, count int, ok bool) {
	fields := strings.Fields(header)
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(fields[2], "+")
	startStr, countStr, hasCount := strings.Cut(spec, ",")
	start, err := strconv.Atoi(startStr)
	if err != nil {
		return 0, 0, false
	}
	count = 1
	if hasCount {
		if count, err = strconv.Atoi(countStr); err != nil {
			return 0, 0, false
		}
	}
	return start, count, true
}

// coverBlock is one profile block: a statement run in a file.
type coverBlock struct {
	file             string // repo-root relative
	start, end, stmt int
}

// uncoveredOnChangedLines returns the uncovered profile blocks whose line span
// overlaps a changed line, merged into ranges per file and sorted. A block is
// uncovered only when every profile line for it has a zero count (a block can
// repeat across test binaries). module and prefix map a profile's import-path
// file names back to repo-root-relative paths.
func uncoveredOnChangedLines(profile, module, prefix string, changed map[string]lineSet) []UncoveredRange {
	covered := map[profileBlockKey]bool{}
	stmts := map[profileBlockKey]int{}
	for _, line := range strings.Split(profile, "\n") {
		k, numStmt, count, ok := parseProfileBlock(line, module, prefix)
		if !ok {
			continue
		}
		stmts[k] = numStmt
		if count > 0 {
			covered[k] = true
		}
	}

	var blocks []coverBlock
	for k, n := range stmts {
		if covered[k] || n == 0 {
			continue
		}
		ls, ok := changed[k.file]
		if !ok || !ls.overlaps(k.start, k.end) {
			continue
		}
		blocks = append(blocks, coverBlock{file: k.file, start: k.start, end: k.end, stmt: n})
	}
	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].file != blocks[j].file {
			return blocks[i].file < blocks[j].file
		}
		if blocks[i].start != blocks[j].start {
			return blocks[i].start < blocks[j].start
		}
		return blocks[i].end < blocks[j].end
	})
	return mergeCoverBlocks(blocks)
}

// profileBlockKey identifies one profile block; a block repeats across test
// binaries, so the counts of equal keys are combined.
type profileBlockKey struct {
	file       string
	start, end int
	cols       string
}

// parseProfileBlock parses one coverage-profile line ("file:l.c,l.c stmts
// count") into its block key, statement count and hit count. ok is false for a
// blank line, the mode header, a malformed line, or a file outside module.
func parseProfileBlock(line, module, prefix string) (k profileBlockKey, numStmt, count int, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "mode:") {
		return k, 0, 0, false
	}
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return k, 0, 0, false
	}
	numStmt, err1 := strconv.Atoi(fields[len(fields)-2])
	count, err2 := strconv.Atoi(fields[len(fields)-1])
	i := strings.LastIndex(fields[0], ":")
	if err1 != nil || err2 != nil || i < 0 {
		return k, 0, 0, false
	}
	file, span := fields[0][:i], fields[0][i+1:]
	from, to, found := strings.Cut(span, ",")
	if !found {
		return k, 0, 0, false
	}
	startLine, err1 := strconv.Atoi(strings.SplitN(from, ".", 2)[0])
	endLine, err2 := strconv.Atoi(strings.SplitN(to, ".", 2)[0])
	if err1 != nil || err2 != nil {
		return k, 0, 0, false
	}
	rel, found := strings.CutPrefix(file, module+"/")
	if !found {
		return k, 0, 0, false
	}
	return profileBlockKey{file: prefix + path.Clean(rel), start: startLine, end: endLine, cols: span}, numStmt, count, true
}

// mergeCoverBlocks merges sorted blocks that overlap or touch within one file
// into a single range, summing their statements.
func mergeCoverBlocks(blocks []coverBlock) []UncoveredRange {
	var out []UncoveredRange
	var cur UncoveredRange
	open := false
	for _, b := range blocks {
		if open && cur.File == b.file && b.start <= cur.End+1 {
			cur.End = max(cur.End, b.end)
			cur.Statements += b.stmt
			continue
		}
		if open {
			out = append(out, cur)
		}
		cur, open = UncoveredRange{File: b.file, Start: b.start, End: b.end, Statements: b.stmt}, true
	}
	if open {
		out = append(out, cur)
	}
	return out
}
