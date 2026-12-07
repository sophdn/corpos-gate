package gate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// reply is one canned fake-runner answer.
type reply struct {
	out  string
	code int
	err  error
}

// diffProfile is the coverage profile the fake `go test` writes. foo/a.go has
// covered, uncovered-and-changed, uncovered-unchanged, repeated and
// zero-statement blocks; foo/new.go is untracked (every line changed); bar
// is a fully covered dependent.
const diffProfile = `mode: set
m/internal/foo/a.go:3.10,5.2 2 1
m/internal/foo/a.go:10.10,12.2 3 0
m/internal/foo/a.go:13.1,13.20 1 0
m/internal/foo/a.go:20.1,22.2 2 0
m/internal/foo/a.go:30.1,31.2 1 0
m/internal/foo/a.go:30.1,31.2 1 1
m/internal/foo/a.go:40.1,40.2 0 0
m/internal/foo/new.go:1.1,2.2 1 0
m/internal/bar/b.go:1.1,9.2 10 1
`

// diffHunks is the zero-context diff of foo/a.go: line 11 modified, line 13
// added, a pure deletion, then a deleted file whose hunks must be ignored.
const diffHunks = `diff --git a/go/internal/foo/a.go b/go/internal/foo/a.go
--- a/go/internal/foo/a.go
+++ b/go/internal/foo/a.go
@@ -11 +11 @@ func x()
-old
+new
@@ -12,0 +13,1 @@
+added
@@ -50,2 +49,0 @@
-gone
@@ bogus
diff --git a/go/internal/foo/gone.go b/go/internal/foo/gone.go
--- a/go/internal/foo/gone.go
+++ /dev/null
@@ -1,3 +0,0 @@
`

// diffFake answers every command DiffCoverage issues, keyed by a short name;
// replies overrides individual answers. The `go test` default writes
// diffProfile to the -coverprofile path.
type diffFake struct {
	replies map[string]reply
	calls   [][]string
}

func (f *diffFake) key(name string, args []string) string {
	if len(args) == 0 {
		return "other"
	}
	switch {
	case name == "git" && args[0] == "merge-base":
		return "merge-base"
	case name == "git" && args[0] == "ls-files":
		return "ls-files"
	case name == "git" && containsArg(args, "--name-only"):
		return "diff-names"
	case name == "git" && containsArg(args, "-U0"):
		return "diff-U0"
	case name == "go" && args[0] == "list" && containsArg(args, "-e"):
		return "list-e"
	case name == "go" && args[0] == "list":
		return "list-f"
	case name == "go" && args[0] == "test":
		return "test"
	case name == "go" && args[0] == "tool":
		return "cover"
	}
	return "other"
}

func (f *diffFake) run(_ context.Context, _, name string, args ...string) (string, int, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	k := f.key(name, args)
	if r, ok := f.replies[k]; ok {
		return r.out, r.code, r.err
	}
	switch k {
	case "merge-base":
		return "abc123def4567890\n", 0, nil
	case "diff-names":
		return "go/internal/foo/a.go\ngo/internal/foo/a_test.go\nREADME.md\n", 0, nil
	case "ls-files":
		return "go/internal/foo/new.go\n", 0, nil
	case "list-e":
		return "m/internal/foo\n", 0, nil
	case "list-f":
		return "m/internal/foo\t\nm/internal/bar\tm/internal/foo\nm/internal/baz\t\n", 0, nil
	case "test":
		for _, a := range args {
			if p, ok := strings.CutPrefix(a, "-coverprofile="); ok {
				if err := os.WriteFile(p, []byte(diffProfile), 0o600); err != nil {
					return "", -1, err
				}
			}
		}
		return "ok\n", 0, nil
	case "cover":
		return "total:\t(statements)\t50.0%\n", 0, nil
	case "diff-U0":
		return diffHunks, 0, nil
	}
	return "", 0, nil
}

// diffRepo makes a repo root holding go/go.mod for module m.
func diffRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go", "go.mod"), []byte("// c\nmodule \"m\"\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func diffConfig() *Config {
	return &Config{
		Stack: "go",
		Units: []Unit{{Dir: "go", Tags: "sqlite_fts5"}},
		Checks: map[string]CheckConfig{"coverage": {
			Enabled: true, Floor: 66, PackageFloor: 95,
			PackageFloorExemptions: []PackageExemption{{Package: "m/internal/bar", Floor: 90, Reason: "r"}},
		}},
	}
}

func runDiff(t *testing.T, f *diffFake, cfg *Config) (*DiffCoverageReport, error) {
	t.Helper()
	root := diffRepo(t)
	return DiffCoverage(context.Background(), cfg, RunEnv{RepoRoot: root, Run: f.run}, "main")
}

func TestDiffCoverage_Report(t *testing.T) {
	f := &diffFake{}
	rep, err := runDiff(t, f, diffConfig())
	if err != nil {
		t.Fatalf("DiffCoverage: %v", err)
	}
	if rep.MergeBase != "abc123def4567890" || rep.Base != "main" {
		t.Fatalf("base = %q / %q", rep.Base, rep.MergeBase)
	}
	if len(rep.Units) != 1 {
		t.Fatalf("units = %+v", rep.Units)
	}
	u := rep.Units[0]
	wantPkgs := []PackageMargin{
		{Package: "m/internal/bar", Changed: false, Percent: 100, Floor: 90, Exempt: true, Statements: 10, Covered: 10},
		{Package: "m/internal/foo", Changed: true, Percent: float64(3) / float64(11) * 100, Floor: 95, Statements: 11, Covered: 3, Needed: 8},
	}
	if !reflect.DeepEqual(u.Packages, wantPkgs) {
		t.Fatalf("packages =\n%+v\nwant\n%+v", u.Packages, wantPkgs)
	}
	wantUnc := []UncoveredRange{
		{File: "go/internal/foo/a.go", Start: 10, End: 13, Statements: 4},
		{File: "go/internal/foo/new.go", Start: 1, End: 2, Statements: 1},
	}
	if !reflect.DeepEqual(u.Uncovered, wantUnc) {
		t.Fatalf("uncovered = %+v, want %+v", u.Uncovered, wantUnc)
	}
	if rep.OK() {
		t.Fatal("foo is below its floor, so OK must be false")
	}
	// The zero-context diff names only the tracked, non-test Go file.
	for _, c := range f.calls {
		if containsArg(c[1:], "-U0") {
			if !reflect.DeepEqual(c[len(c)-2:], []string{"--", "go/internal/foo/a.go"}) {
				t.Fatalf("diff -U0 call = %v", c)
			}
		}
	}

	var b bytes.Buffer
	rep.Write(&b)
	out := b.String()
	for _, want := range []string{
		"changes vs main (merge-base abc123def456)",
		"unit go",
		"100.00%    90*  +10.00  -        m/internal/bar  (dependent)",
		"+8       m/internal/foo\n",
		"go/internal/foo/a.go:10-13  (4 stmt)",
		"uncovered statements on changed lines (2 range(s))",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

func TestDiffCoverage_PassAndSingleLineRange(t *testing.T) {
	f := &diffFake{replies: map[string]reply{
		"ls-files": {},
		"test":     {out: "ok"},
	}}
	cfg := diffConfig()
	cc := cfg.Checks["coverage"]
	cc.PackageFloor = 0 // falls back to the aggregate floor
	cc.Floor = 0
	cfg.Checks["coverage"] = cc
	rep, err := runDiff(t, f, cfg)
	if err != nil {
		t.Fatalf("DiffCoverage: %v", err)
	}
	// The fake test run wrote no profile here, so the temp file is empty.
	if u := rep.Units[0]; len(u.Packages) != 0 || len(u.Uncovered) != 0 {
		t.Fatalf("empty profile produced %+v", u)
	}
	if !rep.OK() {
		t.Fatal("no package below floor must be OK")
	}
	var b bytes.Buffer
	rep.Write(&b)
	if !strings.Contains(b.String(), "uncovered statements on changed lines: none") {
		t.Fatalf("report:\n%s", b.String())
	}

	single := &DiffCoverageReport{Base: "main", MergeBase: "abc", Units: []UnitDiffCoverage{{
		Dir: "go", Uncovered: []UncoveredRange{{File: "a.go", Start: 7, End: 7, Statements: 1}},
	}}}
	b.Reset()
	single.Write(&b)
	if !strings.Contains(b.String(), "    a.go:7  (1 stmt)") || !strings.Contains(b.String(), "merge-base abc)") {
		t.Fatalf("single-line range:\n%s", b.String())
	}
}

func TestDiffCoverage_Notes(t *testing.T) {
	cfg := diffConfig()
	cfg.Checks["coverage"] = CheckConfig{Enabled: false}
	rep, err := runDiff(t, &diffFake{}, cfg)
	if err != nil || !strings.Contains(rep.Units[0].Note, "disabled") {
		t.Fatalf("disabled: %+v %v", rep, err)
	}
	rep, err = runDiff(t, &diffFake{replies: map[string]reply{"diff-names": {}, "ls-files": {}}}, diffConfig())
	if err != nil || !strings.Contains(rep.Units[0].Note, "no changed Go package") {
		t.Fatalf("no change: %+v %v", rep, err)
	}
	var b bytes.Buffer
	rep.Write(&b)
	if !strings.Contains(b.String(), "  no changed Go package") {
		t.Fatalf("note not rendered:\n%s", b.String())
	}
}

func TestDiffCoverage_Errors(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name    string
		replies map[string]reply
		want    string
	}{
		{"merge-base exec", map[string]reply{"merge-base": {err: boom}}, "boom"},
		{"merge-base exit", map[string]reply{"merge-base": {out: "bad ref", code: 128}}, "git merge-base main HEAD failed: bad ref"},
		{"diff exec", map[string]reply{"diff-names": {err: boom}}, "boom"},
		{"diff exit", map[string]reply{"diff-names": {out: "x", code: 1}}, "git diff --name-only"},
		{"ls-files exec", map[string]reply{"ls-files": {err: boom}}, "boom"},
		{"ls-files exit", map[string]reply{"ls-files": {out: "x", code: 1}}, "git ls-files --others failed"},
		{"go list", map[string]reply{"list-e": {err: boom}}, "unit go: boom"},
		{"test exec", map[string]reply{"test": {err: boom}}, "boom"},
		{"test fails", map[string]reply{"test": {out: "--- FAIL: TestX", code: 1}}, "a test failed"},
		{"diff -U0 exec", map[string]reply{"diff-U0": {err: boom}}, "boom"},
		{"diff -U0 exit", map[string]reply{"diff-U0": {out: "x", code: 1}}, "git diff -U0 failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := runDiff(t, &diffFake{replies: c.replies}, diffConfig())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}

	t.Run("stack", func(t *testing.T) {
		_, err := DiffCoverage(context.Background(), &Config{Stack: "ts"}, RunEnv{}, "main")
		if err == nil || !strings.Contains(err.Error(), "stack go only") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing go.mod", func(t *testing.T) {
		_, err := DiffCoverage(context.Background(), diffConfig(), RunEnv{RepoRoot: t.TempDir(), Run: (&diffFake{}).run}, "main")
		if err == nil || !strings.Contains(err.Error(), "go.mod") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("temp dir", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		_, err := runDiff(t, &diffFake{}, diffConfig())
		if err == nil || !strings.Contains(err.Error(), "create coverage temp file") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("profile unreadable", func(t *testing.T) {
		// `go tool cover` removes the profile, so the read after it fails.
		rm := &diffFake{}
		wrapped := func(ctx context.Context, dir, name string, args ...string) (string, int, error) {
			if name == "go" && args[0] == "tool" {
				for _, a := range args {
					if p, ok := strings.CutPrefix(a, "-func="); ok {
						_ = os.Remove(p)
					}
				}
			}
			return rm.run(ctx, dir, name, args...)
		}
		_, err := DiffCoverage(context.Background(), diffConfig(), RunEnv{RepoRoot: diffRepo(t), Run: wrapped}, "main")
		if err == nil || !strings.Contains(err.Error(), "read coverage profile") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestModulePath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(p, []byte("go 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := modulePath(p); err == nil || !strings.Contains(err.Error(), "no module directive") {
		t.Fatalf("err = %v", err)
	}
	if _, err := modulePath(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("a missing go.mod must error")
	}
}

func TestParseHunkNewRange(t *testing.T) {
	cases := []struct {
		in           string
		start, count int
		ok           bool
	}{
		{"@@ -1 +5 @@", 5, 1, true},
		{"@@ -1,2 +5,3 @@ func", 5, 3, true},
		{"@@ -1,2 +5,0 @@", 5, 0, true},
		{"@@ -1", 0, 0, false},
		{"@@ -1 5 @@", 0, 0, false},
		{"@@ -1 +x @@", 0, 0, false},
		{"@@ -1 +5,y @@", 0, 0, false},
	}
	for _, c := range cases {
		s, n, ok := parseHunkNewRange(c.in)
		if s != c.start || n != c.count || ok != c.ok {
			t.Errorf("parseHunkNewRange(%q) = %d,%d,%v want %d,%d,%v", c.in, s, n, ok, c.start, c.count, c.ok)
		}
	}
}

func TestParseDiffHunks(t *testing.T) {
	got := parseDiffHunks(diffHunks + "+++ b/go/internal/foo/a.go\n@@ -90 +90 @@\n")
	ls := got["go/internal/foo/a.go"]
	if !ls.lines[11] || !ls.lines[13] || !ls.lines[90] || len(ls.lines) != 3 {
		t.Fatalf("a.go lines = %v", ls.lines)
	}
	if _, ok := got["go/internal/foo/gone.go"]; ok {
		t.Fatal("a deleted file has no new-side lines")
	}
}

func TestLineSetOverlaps(t *testing.T) {
	if !(lineSet{all: true}).overlaps(1, 1) {
		t.Fatal("all overlaps everything")
	}
	s := lineSet{lines: map[int]bool{5: true}}
	if !s.overlaps(3, 5) || s.overlaps(6, 9) {
		t.Fatal("overlap by line membership")
	}
}

func TestPackageMarginAndNeeded(t *testing.T) {
	if m := (PackageMargin{Percent: 94.5, Floor: 95}).Margin(); m > -0.49 || m < -0.51 {
		t.Fatalf("margin = %v", m)
	}
	cases := []struct {
		stmts, covered, floor, want int
	}{
		{100, 94, 95, 1},
		{100, 95, 95, 0},
		{11, 3, 95, 8},
		{3, 0, 100, 3},
		{1000, 950, 95, 0},
	}
	for _, c := range cases {
		p := packageCoverage{Statements: c.stmts, Covered: c.covered, Floor: c.floor}
		if got := p.needed(); got != c.want {
			t.Errorf("needed(%d/%d @%d) = %d, want %d", c.covered, c.stmts, c.floor, got, c.want)
		}
	}
	if shortSHA("abc") != "abc" {
		t.Fatal("short sha unchanged")
	}
}

// Lines the uncovered scan cannot use are skipped: a foreign module, a missing
// colon or comma, unparseable line numbers or counts.
func TestUncoveredOnChangedLinesSkipsMalformed(t *testing.T) {
	profile := "mode: set\n" + `other/mod/x.go:1.1,2.2 1 0
not-a-profile-line
m/internal/foo/a.go 1 0
m/internal/foo/a.go:7.1,x.2 1 0
m/internal/foo/a.go:x.1,8.2 1 0
m/internal/foo/a.go:7.1;8.2 1 0
m/internal/foo/a.go:7.1,8.2 one 0
m/internal/foo/a.go:7.1,8.2 1 zero
m/internal/foo/a.go:7.1,8.2 1 0
`
	changed := map[string]lineSet{"internal/foo/a.go": {all: true}, "other/mod/x.go": {all: true}}
	got := uncoveredOnChangedLines(profile, "m", "", changed)
	want := []UncoveredRange{{File: "internal/foo/a.go", Start: 7, End: 8, Statements: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// mergeCoverBlocks joins sorted blocks that overlap or touch within one file,
// and keeps a gap of one line or a new file as a separate range.
func TestMergeCoverBlocksBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		blocks []coverBlock
		want   []UncoveredRange
	}{
		{"empty", nil, nil},
		{"adjacent merges", []coverBlock{{"a.go", 1, 3, 1}, {"a.go", 4, 5, 2}},
			[]UncoveredRange{{File: "a.go", Start: 1, End: 5, Statements: 3}}},
		{"contained keeps outer end", []coverBlock{{"a.go", 1, 9, 1}, {"a.go", 2, 3, 1}},
			[]UncoveredRange{{File: "a.go", Start: 1, End: 9, Statements: 2}}},
		{"one-line gap splits", []coverBlock{{"a.go", 1, 3, 1}, {"a.go", 5, 6, 1}},
			[]UncoveredRange{{File: "a.go", Start: 1, End: 3, Statements: 1}, {File: "a.go", Start: 5, End: 6, Statements: 1}}},
		{"new file splits", []coverBlock{{"a.go", 1, 3, 1}, {"b.go", 4, 6, 1}},
			[]UncoveredRange{{File: "a.go", Start: 1, End: 3, Statements: 1}, {File: "b.go", Start: 4, End: 6, Statements: 1}}},
	}
	for _, c := range cases {
		if got := mergeCoverBlocks(c.blocks); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}
