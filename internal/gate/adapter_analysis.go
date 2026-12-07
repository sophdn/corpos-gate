package gate

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// deadcodePackage and nilawayPackage are the `go run` targets of the two
// whole-program analyses; the version comes from the check's pin.
const (
	deadcodePackage = "golang.org/x/tools/cmd/deadcode@"
	nilawayPackage  = "go.uber.org/nilaway/cmd/nilaway@"
)

// deadcodeFinding matches one deadcode finding line ("dir/file.go:L:C: unreachable
// func: Name"). goNoticePrefix starts the go command's own notices, such as
// "go: downloading ..." on a cold module cache; `go run` prints them into the
// same output, and they are not findings.
var deadcodeFinding = regexp.MustCompile(`^[^:]+\.go:\d+:\d+: unreachable func: `)

const goNoticePrefix = "go: "

// runDeadcode runs the pinned deadcode over the unit (strict: tests are not
// roots, so code only tests reach is reported) and FAILS on any finding outside
// the check's exemptions. deadcode exits 0 whatever it finds, so the findings
// are read from its output; a non-zero exit is a run failure (e.g. a build
// error) and fails with the output.
func runDeadcode(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, cc CheckConfig) (res Result) {
	start := time.Now()
	res = Result{Name: name, Tier: tier}
	defer func() { res.Duration = time.Since(start) }()
	args := append([]string{"run", deadcodePackage + cc.DeadcodeVersion}, goTagArgs(unit.Tags, "./...")...)
	out, code, err := env.runner()(ctx, unitDir(env, unit), "go", args...)
	if err != nil {
		res.Err, res.Output = err, out
		return res
	}
	if code != 0 {
		res.Output = "deadcode failed to run:\n" + out
		return res
	}
	var kept, unknown []string
	exempt := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" || strings.HasPrefix(line, goNoticePrefix) {
			continue
		}
		if !deadcodeFinding.MatchString(line) {
			unknown = append(unknown, line)
			continue
		}
		if exemptPath(line, cc.Exemptions) {
			exempt++
			continue
		}
		kept = append(kept, line)
	}
	if len(unknown) > 0 {
		res.Output = "deadcode printed unrecognised output (neither a finding nor a go command notice):\n" +
			strings.Join(unknown, "\n")
		return res
	}
	if len(kept) == 0 {
		res.OK = true
		res.Output = fmt.Sprintf("no unreachable code (%d exempt finding(s))", exempt)
		return res
	}
	res.Output = fmt.Sprintf("%d unreachable function(s) outside the exemptions (%d exempt). Delete dead code; "+
		"code only tests reach belongs in a _test.go file:\n%s", len(kept), exempt, strings.Join(kept, "\n"))
	return res
}

// exemptPath reports whether a deadcode finding ("dir/file.go:L:C: ...") is
// exempt: in the named file, when an exemption path ends in .go, or under the
// named unit-relative package directory otherwise.
func exemptPath(finding string, exemptions []PathExemption) bool {
	file, _, _ := strings.Cut(finding, ":")
	for _, ex := range exemptions {
		if strings.HasSuffix(ex.Path, ".go") {
			if file == ex.Path {
				return true
			}
			continue
		}
		if strings.HasPrefix(file, strings.TrimSuffix(ex.Path, "/")+"/") {
			return true
		}
	}
	return false
}

// ansiEscape matches terminal color sequences, stripped from nilaway output.
var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*m")

// runNilaway runs the pinned nilaway over the unit's own module only (its
// dependencies are never analyzed), excluding each exempt package. Findings
// FAIL the check unless it is report-only, which passes and surfaces them.
// Build tags do not apply: nilaway's -tags flag is a no-op, and the analyzed
// packages build without them.
func runNilaway(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit, cc CheckConfig) (res Result) {
	start := time.Now()
	res = Result{Name: name, Tier: tier}
	defer func() { res.Duration = time.Since(start) }()
	dir := unitDir(env, unit)
	modOut, code, err := env.runner()(ctx, dir, "go", "list", "-m")
	if err != nil || code != 0 {
		res.Err = err
		res.Output = "nilaway: cannot read the unit's module path (go list -m):\n" + modOut
		return res
	}
	module := strings.TrimSpace(modOut)
	args := []string{"run", nilawayPackage + cc.NilawayVersion, "-pretty-print=false", "-include-pkgs=" + module}
	if len(cc.Exemptions) > 0 {
		pkgs := make([]string, 0, len(cc.Exemptions))
		for _, ex := range cc.Exemptions {
			pkgs = append(pkgs, module+"/"+strings.TrimSuffix(ex.Path, "/"))
		}
		args = append(args, "-exclude-pkgs="+strings.Join(pkgs, ","))
	}
	out, code, err := env.runner()(ctx, dir, "go", append(args, "./...")...)
	res.Output = ansiEscape.ReplaceAllString(out, "")
	if err != nil {
		res.Err = err
		return res
	}
	if code == 0 {
		res.OK = true
		return res
	}
	if cc.ReportOnly {
		res.OK, res.Report = true, true
		res.Output = "nilaway (report-only) findings:\n" + res.Output
		return res
	}
	return res
}
