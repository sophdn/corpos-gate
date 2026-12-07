package gate

import (
	"context"
	"strings"
	"testing"
)

// govulnStdlibOnly is govulncheck v1.3.0 output for the common failure: a
// stale toolchain patch pin turns the vuln check red for every commit.
const govulnStdlibOnly = `=== Symbol Results ===

Vulnerability #1: GO-2026-6809
    Distrust compromised intermediate certificates in crypto/x509
  More info: https://pkg.go.dev/vuln/GO-2026-6809
  Standard library
    Found in: crypto/x509@go1.26.9
    Fixed in: crypto/x509@go1.26.10
    Example traces found:
      #1: internal/report/render.go:40:14: report.Render calls fmt.Fprintf, which eventually calls x509.Certificate.Verify

Your code is affected by 1 vulnerability from the Go standard library.
This scan found no other vulnerabilities in packages you import or modules you
require.
Use '-show verbose' for more details.
exit status 3
`

// govulnMixed has two standard-library findings fixed in different patch
// releases, one module finding, and an informational Package Results finding
// that must not be counted (only Symbol Results are reachable).
const govulnMixed = `=== Symbol Results ===

Vulnerability #1: GO-2026-5026
    Unbounded memory in net/http
  Standard library
    Found in: net/http@go1.26.5
    Fixed in: net/http@go1.26.6

Vulnerability #2: GO-2026-5972
    Panic in encoding/asn1
  Standard library
    Found in: encoding/asn1@go1.26.5
    Fixed in: encoding/asn1@go1.26.9

Vulnerability #3: GO-2026-7001
    Bad parse in golang.org/x/net/html
  Module: golang.org/x/net
    Found in: golang.org/x/net@v0.40.0
    Fixed in: golang.org/x/net@v0.41.0

=== Package Results ===

Vulnerability #1: GO-2026-7777
  Module: golang.org/x/text
    Found in: golang.org/x/text@v0.20.0
    Fixed in: golang.org/x/text@v0.21.0
`

func TestGoVulnFailSummaryStdlibOnlyNamesTheToolchainBump(t *testing.T) {
	got := goVulnFailSummary(govulnStdlibOnly)
	for _, want := range []string{"Go toolchain is behind", "GO-2026-6809", "toolchain go1.26.10"} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary missing %q: %q", want, got)
		}
	}
}

func TestGoVulnFailSummaryMixedSplitsToolchainFromModules(t *testing.T) {
	got := goVulnFailSummary(govulnMixed)
	for _, want := range []string{
		"3 reachable",
		"2 in the standard library",
		"toolchain go1.26.9", // the highest fix, not the first one listed
		"1 in modules",
		"GO-2026-7001",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "GO-2026-7777") {
		t.Fatalf("a Package Results finding is not reachable and must not be counted: %q", got)
	}
}

func TestGoVulnFailSummaryEdgeCases(t *testing.T) {
	if got := goVulnFailSummary("go: downloading something\nexit status 1\n"); got != "" {
		t.Fatalf("output with no findings should leave the default summary: %q", got)
	}
	noFix := strings.Replace(govulnStdlibOnly, "    Fixed in: crypto/x509@go1.26.10\n", "", 1)
	if got := goVulnFailSummary(noFix); strings.Contains(got, "toolchain go") || !strings.Contains(got, "no fixed Go release") {
		t.Fatalf("a stdlib finding with no fix must not name a bump: %q", got)
	}
	if goVersionLess("go1.26.10", "go1.26.9") || !goVersionLess("go1.26.9", "go1.26.10") || !goVersionLess("go1.26.10", "go1.27.0") {
		t.Fatal("goVersionLess must compare numerically, not as text")
	}
}

func TestVulnFailureCarriesTheSummary(t *testing.T) {
	cfg := goCfg(map[string]CheckConfig{"vuln": {Enabled: true, Tier: "pre-push"}})
	f := &fakeRunner{respond: func(_ string, args []string) (string, int, error) {
		if len(args) >= 1 && args[0] == "tool" {
			return govulnStdlibOnly, 3, nil
		}
		return "all modules verified\n", 0, nil
	}}
	r := findCheck(t, GoChecks(cfg), "vuln").Run(context.Background(), f.env("/repo"))
	if r.OK {
		t.Fatalf("a reachable finding must fail the check: %+v", r)
	}
	// The public Result has no separate summary field: the summary leads the
	// output, so it is the first line printed under the failing check.
	first, _, _ := strings.Cut(r.Output, "\n")
	if !strings.Contains(first, "the Go toolchain is behind") || !strings.Contains(first, "toolchain go1.26.10") {
		t.Fatalf("the failing check should lead with the bump summary: %q", r.Output)
	}
	if !strings.Contains(r.Output, "all modules verified") || !strings.Contains(r.Output, "Vulnerability #1") {
		t.Fatalf("the raw output should follow the summary: %q", r.Output)
	}

	// A failure with no recognizable finding keeps the raw output alone.
	odd := &fakeRunner{respond: func(_ string, args []string) (string, int, error) {
		if len(args) >= 1 && args[0] == "tool" {
			return "govulncheck: loading packages failed\n", 1, nil
		}
		return "all modules verified\n", 0, nil
	}}
	if r := findCheck(t, GoChecks(cfg), "vuln").Run(context.Background(), odd.env("/repo")); r.OK || strings.Contains(r.Output, "vuln —") {
		t.Fatalf("an unrecognized failure should fail with no summary: %+v", r)
	}

	pass := &fakeRunner{}
	if r := findCheck(t, GoChecks(cfg), "vuln").Run(context.Background(), pass.env("/repo")); !r.OK || strings.Contains(r.Output, "vuln —") {
		t.Fatalf("a passing check has no summary: %+v", r)
	}
}
