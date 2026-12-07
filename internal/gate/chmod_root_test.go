package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chmodSrc wraps test-function bodies in a parseable _test.go file.
func chmodSrc(body string) []byte {
	return []byte("package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" + body + "\n")
}

func TestChmodWithoutRootSkip(t *testing.T) {
	cases := []struct {
		name string
		body string
		hits int
	}{
		{"no skip", `func TestX(t *testing.T) { _ = os.Chmod("d", 0o000) }`, 1},
		{"skip at the top", `func TestX(t *testing.T) {
	if os.Geteuid() == 0 { t.Skip("root") }
	_ = os.Chmod("d", 0o000)
}`, 0},
		{"skip and chmod in the same subtest", `func TestX(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		if os.Geteuid() == 0 { t.Skip("root") }
		_ = os.Chmod("d", 0o500)
	})
}`, 0},
		{"skip in the test, chmod in a subtest", `func TestX(t *testing.T) {
	if os.Geteuid() == 0 { t.Skip("root") }
	t.Run("a", func(t *testing.T) { _ = os.Chmod("d", 0o555) })
}`, 0},
		{"skip only in a sibling subtest", `func TestX(t *testing.T) {
	t.Run("a", func(t *testing.T) { if os.Geteuid() == 0 { t.Skip("root") } })
	t.Run("b", func(t *testing.T) { _ = os.Chmod("d", 0o444) })
}`, 1},
		{"owner keeps read and write", `func TestX(t *testing.T) {
	_ = os.Chmod("d", 0o755)
	_ = os.Chmod("f", 0o644)
	_ = os.Chmod("f", 0o600)
}`, 0},
		{"write-only, legacy octal, and zero", `func TestX(t *testing.T) {
	_ = os.Chmod("f", 0o200)
	_ = os.Chmod("d", 0555)
	_ = os.Chmod("d", 0)
}`, 3},
		{"computed mode is not checked", `func TestX(t *testing.T) {
	m := os.FileMode(0)
	_ = os.Chmod("d", m)
}`, 0},
		{"a helper outside a test", `func lock(p string) error { return os.Chmod(p, 0o000) }`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := chmodWithoutRootSkip("x_test.go", chmodSrc(tc.body))
			if len(hits) != tc.hits {
				t.Fatalf("hits = %d %v, want %d", len(hits), hits, tc.hits)
			}
		})
	}
}

func TestChmodWithoutRootSkipNamesTheLine(t *testing.T) {
	hits := chmodWithoutRootSkip("a/x_test.go", chmodSrc(`func TestX(t *testing.T) {
	_ = os.Chmod("d", 0o000)
}`))
	if len(hits) != 1 || !strings.HasPrefix(hits[0], "a/x_test.go:9: os.Chmod to 0 ") {
		t.Fatalf("hits = %v", hits)
	}
}

func TestChmodWithoutRootSkipIgnoresUnparseableFiles(t *testing.T) {
	if hits := chmodWithoutRootSkip("x_test.go", []byte("package p\nfunc {")); hits != nil {
		t.Fatalf("hits = %v, want nil for a file the compiler will reject", hits)
	}
}

// TestChmodRootSkipCheck runs the gate check over a repo: only _test.go files
// under the unit are read, and a hit fails the check with the fix idiom.
func TestChmodRootSkipCheck(t *testing.T) {
	r := runTestFileCheck(t, "chmod-root-skip", map[string]string{
		"go/a/bad_test.go": `func TestX(t *testing.T) { _ = os.Chmod("d", 0o000) }`,
		"go/a/good_test.go": `func TestY(t *testing.T) {
	if os.Geteuid() == 0 { t.Skip("root") }
	_ = os.Chmod("d", 0o000)
}`,
		"go/a/prod.go":    `func lock() { _ = os.Chmod("d", 0o000) }`,
		"other/c_test.go": `func TestZ(t *testing.T) { _ = os.Chmod("d", 0o000) }`,
	})
	if r.OK {
		t.Fatalf("a chmod without a root skip must fail: %+v", r)
	}
	if !strings.Contains(r.Output, "go/a/bad_test.go:8") || strings.Contains(r.Output, "good_test") ||
		strings.Contains(r.Output, "prod.go") || strings.Contains(r.Output, "other/") || !strings.Contains(r.Output, "os.Geteuid() == 0") {
		t.Fatalf("output:\n%s", r.Output)
	}
}

func TestChmodRootSkipCheckPassesAndSurfacesGitErrors(t *testing.T) {
	checkPassesAndSurfacesGitErrors(t, "chmod-root-skip")
}

// runTestFileCheck writes files (each body wrapped by chmodSrc) into a temp
// repo, reports them all plus a deleted test file as tracked, and runs the
// named go-stack check over the go unit.
func runTestFileCheck(t *testing.T, check string, files map[string]string) Result {
	t.Helper()
	root := t.TempDir()
	tracked := "go/a/deleted_test.go\n"
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, chmodSrc(body), 0o644); err != nil {
			t.Fatal(err)
		}
		tracked += rel + "\n"
	}
	f := &fakeRunner{respond: func(string, []string) (string, int, error) { return tracked, 0, nil }}
	cc := CheckConfig{Enabled: true, Tier: "pre-commit"}
	return findCheck(t, GoChecks(goCfg(map[string]CheckConfig{check: cc})), check).Run(context.Background(), RunEnv{RepoRoot: root, Run: f.run})
}

// checkPassesAndSurfacesGitErrors: with no test files the named check passes,
// and a failed git listing is an infrastructure error, not a pass.
func checkPassesAndSurfacesGitErrors(t *testing.T, check string) {
	t.Helper()
	root := t.TempDir()
	cc := CheckConfig{Enabled: true, Tier: "pre-commit"}
	clean := &fakeRunner{respond: func(string, []string) (string, int, error) { return "", 0, nil }}
	r := findCheck(t, GoChecks(goCfg(map[string]CheckConfig{check: cc})), check).Run(context.Background(), RunEnv{RepoRoot: root, Run: clean.run})
	if !r.OK {
		t.Fatalf("no test files must pass: %+v", r)
	}
	broken := &fakeRunner{respond: func(string, []string) (string, int, error) { return "fatal", 128, nil }}
	r = findCheck(t, GoChecks(goCfg(map[string]CheckConfig{check: cc})), check).Run(context.Background(), RunEnv{RepoRoot: root, Run: broken.run})
	if r.Err == nil {
		t.Fatalf("a git failure must be an infrastructure error: %+v", r)
	}
}
