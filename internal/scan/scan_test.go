package scan

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// fakeHost answers the commands the scan runs for three repos: a Go repo
// with one unit, a TypeScript repo, and a repo with no gate.yml.
type fakeHost struct {
	calls  []string
	jscpdV string
	// fail, when it returns ok, answers a command instead of the defaults.
	fail func(dir, cmd string) (out string, code int, err error, ok bool)
	// report replaces the jscpd report body.
	report string
}

const (
	alphaPath = "/r/alpha"
	webPath   = "/r/web"
	opsPath   = "/r/ops"
)

func (h *fakeHost) run(_ context.Context, dir, name string, args ...string) (string, int, error) {
	cmd := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, dir+": "+cmd)
	if h.fail != nil {
		if out, code, err, ok := h.fail(dir, cmd); ok {
			return out, code, err
		}
	}
	switch {
	case cmd == "git ls-files":
		return map[string]string{
			alphaPath: "go/internal/a.go\ngo/internal/b.go\ngo/internal/testdata/x.go\nREADME.md\ngo/gen/mirror.go\n",
			webPath:   "src/app.ts\nsrc/app.module.css\nnode_modules/x/i.js\n",
			opsPath:   "run.sh\n",
		}[dir], 0, nil
	case strings.HasPrefix(cmd, "git log --since=2025-10-11 "):
		return map[string]string{
			alphaPath: "go/internal/a.go\n\ngo/internal/a.go\ngo/internal/b.go\n",
			webPath:   "src/app.ts\n",
			opsPath:   "run.sh\nrun.sh\nrun.sh\n",
		}[dir], 0, nil
	case strings.Contains(cmd, gocognitPackage):
		return "go: downloading github.com/uudashr/gocognit v1.2.1\n" +
			`[{"Complexity":12,"Pos":{"Filename":"internal/a.go"}},{"Complexity":40,"Pos":{"Filename":"internal/b.go"}}]`, 0, nil
	case strings.Contains(cmd, "golangci-lint") && strings.Contains(cmd, "config verify"):
		return "", 0, nil
	case strings.Contains(cmd, "golangci-lint") && strings.Contains(cmd, " run "):
		return "internal/a.go:3:2: Error return value is not checked (errcheck)\n1 issues.\n", 1, nil
	case strings.HasPrefix(cmd, "npx --no-install eslint"):
		return `[{"filePath":"/r/web/src/app.ts","messages":[{"ruleId":"sonarjs/cognitive-complexity","severity":2,"line":4,"message":"Refactor this function to reduce its Cognitive Complexity from 6 to the 0 allowed."}]}]`, 1, nil
	case cmd == "jscpd --version":
		return "jscpd " + h.jscpdV + "\n", 0, nil
	case strings.HasPrefix(cmd, "jscpd --reporters json"):
		return "", 0, nil
	}
	return "", 0, nil
}

func (h *fakeHost) readFile(p string) ([]byte, error) {
	if p != filepath.Join("/work", "jscpd-report.json") {
		return nil, fmt.Errorf("unexpected read %s", p)
	}
	if h.report != "" {
		return []byte(h.report), nil
	}
	return []byte(`{"duplicates":[{"format":"go","lines":20,"tokens":150,
	 "firstFile":{"name":"/r/alpha/go/internal/a.go","start":5,"end":24},
	 "secondFile":{"name":"/r/ops/run.sh","start":1,"end":20}}]}`), nil
}

func loadConfig(p string) (*gate.Config, error) {
	switch p {
	case filepath.Join(alphaPath, "gate.yml"):
		return &gate.Config{Stack: "go", Units: []gate.Unit{{Dir: "go"}}, Checks: map[string]gate.CheckConfig{
			"lint": {Enabled: true, Tier: "pre-commit", GolangciVersion: "v2.14.0"},
		}}, nil
	case filepath.Join(webPath, "gate.yml"):
		return &gate.Config{Stack: "ts", Units: []gate.Unit{{Dir: "."}}}, nil
	}
	return nil, fmt.Errorf("read gate config %s: %w", p, fs.ErrNotExist)
}

func scanOptions() Options {
	return Options{
		Repos:           []Repo{{Name: "alpha", Path: alphaPath}, {Name: "web", Path: webPath}, {Name: "ops", Path: opsPath}},
		WorkDir:         "/work",
		Top:             10,
		ChurnMonths:     12,
		JscpdVersion:    "5.3.2",
		GocognitVersion: "v1.2.1",
		Ignore:          []string{"alpha/go/gen/**"},
	}
}

func (h *fakeHost) deps() Deps {
	return Deps{
		Run:        h.run,
		ReadFile:   h.readFile,
		LoadConfig: loadConfig,
		Now:        func() time.Time { return time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC) },
	}
}

func TestRunEndToEnd(t *testing.T) {
	h := &fakeHost{jscpdV: "5.3.2"}
	rep, err := Run(context.Background(), h.deps(), scanOptions())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if rep.GeneratedAt != "2026-10-11T12:00:00Z" || rep.Clones != 1 || rep.CrossRepo != 1 || rep.TotalFindings != 2 {
		t.Fatalf("report header = %+v", rep)
	}
	// The lint error ranks first; the clone (a warning) second.
	if f := rep.Findings[0]; f.Repo != "alpha" || f.File != "go/internal/a.go" || f.Line != 3 || f.Tool != "lint" || f.Hotspot != 24 {
		t.Errorf("first finding = %+v", f)
	}
	if f := rep.Findings[1]; f.Tool != "jscpd" || f.Related == nil || f.Related.Repo != "ops" {
		t.Errorf("second finding = %+v", f)
	}
	// b.go: 1 commit x 40 = 40; a.go: 2 x 12 = 24; run.sh: 3 x 1 = 3; app.ts: 1 x 6 = 6.
	var spots []string
	for _, s := range rep.Hotspots {
		spots = append(spots, fmt.Sprintf("%s/%s=%d", s.Repo, s.File, s.Score))
	}
	want := "alpha/go/internal/b.go=40 alpha/go/internal/a.go=24 web/src/app.ts=6 ops/run.sh=3 web/src/app.module.css=0"
	if got := strings.Join(spots, " "); got != want {
		t.Errorf("hotspots = %s\nwant      %s", got, want)
	}
	// Fixture, vendored, non-source, and ignored files are not scanned.
	for _, s := range rep.Hotspots {
		if strings.Contains(s.File, "testdata") || strings.Contains(s.File, "node_modules") || strings.Contains(s.File, "gen/") || s.File == "README.md" {
			t.Errorf("unexpected file in hotspots: %s", s.File)
		}
	}
	if len(rep.Repos) != 3 || rep.Repos[2].Stack != "unknown" || len(rep.Repos[2].Notes) != 1 || !strings.Contains(rep.Repos[2].Notes[0], "no gate.yml") {
		t.Errorf("repo summaries = %+v", rep.Repos)
	}
	if rep.Repos[0].Findings != 1 || rep.Repos[0].Files != 2 {
		t.Errorf("alpha summary = %+v", rep.Repos[0])
	}
}

func TestRunRefusesAnUnpinnedOrWrongJscpd(t *testing.T) {
	opts := scanOptions()
	opts.JscpdVersion = ""
	if _, err := Run(context.Background(), (&fakeHost{jscpdV: "5.3.2"}).deps(), opts); err == nil || !strings.Contains(err.Error(), "jscpd_version") {
		t.Fatalf("want an unpinned-jscpd error, got %v", err)
	}
	if _, err := Run(context.Background(), (&fakeHost{jscpdV: "5.4.1"}).deps(), scanOptions()); err == nil || !strings.Contains(err.Error(), "pins 5.3.2") {
		t.Fatalf("want a version-mismatch error, got %v", err)
	}
}

func TestRunNotesAMissingGocognitPin(t *testing.T) {
	opts := scanOptions()
	opts.GocognitVersion = ""
	rep, err := Run(context.Background(), (&fakeHost{jscpdV: "5.3.2"}).deps(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if notes := strings.Join(rep.Repos[0].Notes, ";"); !strings.Contains(notes, "gocognit_version") {
		t.Fatalf("alpha notes = %q, want the missing pin named", notes)
	}
}

func TestRunNeedsRepos(t *testing.T) {
	if _, err := Run(context.Background(), (&fakeHost{}).deps(), Options{JscpdVersion: "5.3.2"}); err == nil {
		t.Fatal("want an error with no repos")
	}
}

func TestCompileIgnore(t *testing.T) {
	res := compileIgnore([]string{"alpha/go/internal/*core/**", "web/src/*.gen.ts", "alpha/odd(name)+.go"})
	for file, want := range map[string]bool{
		"alpha/go/internal/vendorcore/a/b.go": true,
		"alpha/go/internal/vendor/a.go":       false,
		"web/src/types.gen.ts":                true,
		"web/src/deep/types.gen.ts":           false,
		"alpha/odd(name)+.go":                 true,
		"alpha/oddname.go":                    false,
	} {
		if got := ignored(file, res); got != want {
			t.Errorf("ignored(%s) = %v, want %v", file, got, want)
		}
	}
}

// failOn makes the one command whose text starts with prefix (in dir, when
// dir is set) return out/code/err.
func failOn(dir, prefix, out string, code int, err error) func(string, string) (string, int, error, bool) {
	return func(d, cmd string) (string, int, error, bool) {
		if strings.HasPrefix(cmd, prefix) && (dir == "" || d == dir) {
			return out, code, err, true
		}
		return "", 0, nil, false
	}
}

// TestRunFailuresStopTheScan: a failure that leaves the report wrong for
// every repo is an error, never a partial report.
func TestRunFailuresStopTheScan(t *testing.T) {
	boom := fmt.Errorf("boom")
	cases := []struct {
		name   string
		fail   func(string, string) (string, int, error, bool)
		report string
		want   string
	}{
		{"git ls-files", failOn(webPath, "git ls-files", "fatal: not a git repo", 128, nil), "", "git ls-files failed"},
		{"git log", failOn(alphaPath, "git log", "", 0, boom), "", "git log failed"},
		{"jscpd missing", failOn("", "jscpd --version", "", -1, boom), "", "jscpd is not installed"},
		{"jscpd run", failOn("", "jscpd --reporters", "panic", 101, nil), "", "jscpd failed"},
		{"jscpd report", nil, "not json", "parse jscpd report"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHost{jscpdV: "5.3.2", fail: tc.fail, report: tc.report}
			if _, err := Run(context.Background(), h.deps(), scanOptions()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, err)
			}
		})
	}
}

// TestRunMissingReportFile: jscpd ran but wrote nothing readable.
func TestRunMissingReportFile(t *testing.T) {
	h := &fakeHost{jscpdV: "5.3.2"}
	d := h.deps()
	d.ReadFile = func(string) ([]byte, error) { return nil, fs.ErrNotExist }
	if _, err := Run(context.Background(), d, scanOptions()); err == nil || !strings.Contains(err.Error(), "read jscpd report") {
		t.Fatalf("want a read error, got %v", err)
	}
}

// TestRunPerRepoFailuresBecomeNotes: a source that fails for one repo is a
// note on that repo, so the rest of the report still stands.
func TestRunPerRepoFailuresBecomeNotes(t *testing.T) {
	cases := []struct {
		name string
		fail func(string, string) (string, int, error, bool)
		repo int
		want string
	}{
		{"gocognit exits", failOn("", "go run "+gocognitPackage, "build failed", 1, nil), 0, "gocognit failed"},
		{"gocognit bad output", failOn("", "go run "+gocognitPackage, "no json here", 0, nil), 0, "parse gocognit output"},
		{"eslint crashes", failOn("", "npx --no-install eslint", "Oops! rule not found", 2, nil), 1, "eslint failed"},
		{"eslint bad output", failOn("", "npx --no-install eslint", "garbage", 0, nil), 1, "parse eslint output"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHost{jscpdV: "5.3.2", fail: tc.fail}
			rep, err := Run(context.Background(), h.deps(), scanOptions())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if notes := strings.Join(rep.Repos[tc.repo].Notes, ";"); !strings.Contains(notes, tc.want) {
				t.Fatalf("notes = %q, want %q", notes, tc.want)
			}
		})
	}
}

// TestRunCheckWithoutFileLines: a failing check whose output names no file
// still yields one finding, pinned to gate.yml.
func TestRunCheckWithoutFileLines(t *testing.T) {
	rep := runScanFailing(t, func(_, cmd string) (string, int, error, bool) {
		if strings.Contains(cmd, "golangci-lint") && !strings.Contains(cmd, "config verify") {
			return "level=error msg=\"typechecking error\"\n", 3, nil, true
		}
		return "", 0, nil, false
	})
	f := rep.Findings[0]
	if f.File != "gate.yml" || f.Tool != "lint" || !strings.Contains(f.Message, "typechecking error") {
		t.Fatalf("first finding = %+v", f)
	}
}

// TestRunCheckSkippedOrBroken: a skipped or un-runnable check is a note.
func TestRunCheckSkippedOrBroken(t *testing.T) {
	rep := runScanFailing(t, func(_, cmd string) (string, int, error, bool) {
		if strings.Contains(cmd, "golangci-lint") {
			return "", -1, fmt.Errorf("exec: go not found"), true
		}
		return "", 0, nil, false
	})
	if notes := strings.Join(rep.Repos[0].Notes, ";"); !strings.Contains(notes, "check lint could not run") {
		t.Fatalf("alpha notes = %q", notes)
	}
}

// TestRunShellAndBrokenConfig: a shell-stack repo runs its shell check; a
// gate.yml that fails to load is a note.
func TestRunShellAndBrokenConfig(t *testing.T) {
	h := &fakeHost{jscpdV: "5.3.2"}
	d := h.deps()
	d.LoadConfig = func(p string) (*gate.Config, error) {
		switch p {
		case filepath.Join(alphaPath, "gate.yml"):
			return nil, fmt.Errorf("parse gate config: line 3: bad")
		case filepath.Join(opsPath, "gate.yml"):
			return &gate.Config{Stack: "shell", Units: []gate.Unit{{Dir: "."}}}, nil
		}
		return loadConfig(p)
	}
	rep, err := Run(context.Background(), d, scanOptions())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if notes := strings.Join(rep.Repos[0].Notes, ";"); !strings.Contains(notes, "did not load") {
		t.Errorf("alpha notes = %q", notes)
	}
	if rep.Repos[2].Stack != "shell" {
		t.Errorf("ops stack = %q", rep.Repos[2].Stack)
	}
}

// TestRunWithNoSourceSkipsJscpd: nothing to compare means no jscpd run.
func TestRunWithNoSourceSkipsJscpd(t *testing.T) {
	h := &fakeHost{jscpdV: "5.3.2", fail: func(_, cmd string) (string, int, error, bool) {
		return "", 0, nil, cmd == "git ls-files"
	}}
	rep, err := Run(context.Background(), h.deps(), scanOptions())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, c := range h.calls {
		if strings.Contains(c, "jscpd") {
			t.Fatalf("jscpd ran with no files: %s", c)
		}
	}
	if rep.Clones != 0 {
		t.Fatalf("clones = %d", rep.Clones)
	}
}

// runScanFailing runs a scan whose host answers commands through fail, and
// fails the test if the scan itself errors.
func runScanFailing(t *testing.T, fail func(dir, cmd string) (string, int, error, bool)) Report {
	t.Helper()
	h := &fakeHost{jscpdV: "5.3.2", fail: fail}
	rep, err := Run(context.Background(), h.deps(), scanOptions())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}
