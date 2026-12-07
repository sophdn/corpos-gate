package gate

import (
	"strings"
	"testing"
)

// TestRootDependentTestCode pins what root-proof-tests flags: a chmod that
// locks the owner out (guarded or not: a root skip still loses the coverage
// in CI) and a user-id comparison with 0, in either operand order.
func TestRootDependentTestCode(t *testing.T) {
	cases := []struct {
		name string
		body string
		hits int
	}{
		{"chmod with no skip", `func TestX(t *testing.T) { _ = os.Chmod("d", 0o000) }`, 1},
		{"chmod behind a root skip is still flagged, as is the skip", `func TestX(t *testing.T) {
	if os.Geteuid() == 0 { t.Skip("root") }
	_ = os.Chmod("d", 0o500)
}`, 2},
		{"a non-root-only branch", `func TestX(t *testing.T) {
	if os.Geteuid() != 0 { t.Log("x") }
}`, 1},
		{"zero on the left, Getuid, syscall form", `func TestX(t *testing.T) {
	_ = 0 == os.Getuid()
	_ = syscall.Geteuid() == 0
}`, 2},
		{"owner keeps read and write", `func TestX(t *testing.T) {
	_ = os.Chmod("d", 0o755)
	_ = os.Chmod("f", 0o600)
}`, 0},
		{"a uid compared with something else is not a root branch", `func TestX(t *testing.T) {
	uid := 7
	_ = os.Getuid() == uid
	_ = os.Geteuid() > 0
	_ = os.Getpid() == 0
	_ = x.Geteuid() == 0
}`, 0},
		{"computed mode is not checked", `func TestX(t *testing.T) {
	m := os.FileMode(0)
	_ = os.Chmod("d", m)
}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := rootDependentTestCode("x_test.go", chmodSrc(tc.body))
			if len(hits) != tc.hits {
				t.Fatalf("hits = %d %v, want %d", len(hits), hits, tc.hits)
			}
		})
	}
}

// TestRootDependentTestCodeNamesTheLine: each hit names file, line and why.
func TestRootDependentTestCodeNamesTheLine(t *testing.T) {
	hits := rootDependentTestCode("a/x_test.go", chmodSrc(`func TestX(t *testing.T) {
	if os.Geteuid() == 0 { t.Skip("root") }
	_ = os.Chmod("d", 0)
}`))
	if len(hits) != 2 || hits[0] != "a/x_test.go:9: os.Geteuid() compared with 0 (the test branches on root)" ||
		hits[1] != "a/x_test.go:10: os.Chmod to 0 (root ignores permission bits)" {
		t.Fatalf("hits = %q", hits)
	}
}

func TestRootDependentTestCodeIgnoresUnparseableFiles(t *testing.T) {
	if hits := rootDependentTestCode("x_test.go", []byte("package p\nfunc {")); hits != nil {
		t.Fatalf("hits = %v, want nil for a file the compiler will reject", hits)
	}
}

// TestRootProofTestsCheck runs the gate check over a repo: only _test.go files
// under the unit are read, and a hit fails with the root-proof inputs named.
func TestRootProofTestsCheck(t *testing.T) {
	r := runTestFileCheck(t, "root-proof-tests", map[string]string{
		"go/a/skip_test.go": `func TestY(t *testing.T) {
	if os.Geteuid() == 0 { t.Skip("root") }
}`,
		"go/a/good_test.go": `func TestZ(t *testing.T) { _ = os.Chmod("d", 0o755) }`,
		"go/a/prod.go":      `func lock() { _ = os.Chmod("d", 0o000) }`,
		"other/c_test.go":   `func TestW(t *testing.T) { _ = os.Chmod("d", 0o000) }`,
	})
	if r.OK {
		t.Fatalf("a root skip must fail: %+v", r)
	}
	if !strings.Contains(r.Output, "go/a/skip_test.go:9") || strings.Contains(r.Output, "good_test") ||
		strings.Contains(r.Output, "prod.go") || strings.Contains(r.Output, "other/") || !strings.Contains(r.Output, "dangling symlink") {
		t.Fatalf("output:\n%s", r.Output)
	}
}

func TestRootProofTestsCheckPassesAndSurfacesGitErrors(t *testing.T) {
	checkPassesAndSurfacesGitErrors(t, "root-proof-tests")
}
