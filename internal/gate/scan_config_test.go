package gate

import (
	"reflect"
	"strings"
	"testing"
)

const scanYAML = `stack: go
units:
  - dir: go
checks:
  lint: { enabled: true, tier: pre-commit, golangci_version: v2.14.0 }
  vet:  { enabled: true, tier: pre-commit }
custom:
  - name: guard
    cmd: "true"
    tier: pre-push
scan:
  repos: [".", "../sibling"]
  jscpd_version: 5.3.2
  gocognit_version: v1.2.1
  ignore: ["go/internal/vendorcore/**"]
  churn_months: 6
  top: 20
`

// TestLoadScanBlock: the optional scan block parses into ScanConfig.
func TestLoadScanBlock(t *testing.T) {
	cfg, err := Load(writeConfig(t, scanYAML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := &ScanConfig{
		Repos:           []string{".", "../sibling"},
		JscpdVersion:    "5.3.2",
		GocognitVersion: "v1.2.1",
		Ignore:          []string{"go/internal/vendorcore/**"},
		ChurnMonths:     6,
		Top:             20,
	}
	if !reflect.DeepEqual(cfg.Scan, want) {
		t.Fatalf("scan = %+v, want %+v", cfg.Scan, want)
	}
}

// TestLoadScanBlockInvalid: negative counts and empty repo entries are rejected.
func TestLoadScanBlockInvalid(t *testing.T) {
	cases := map[string]string{
		"negative top":          "  top: -1\n",
		"negative churn months": "  churn_months: -3\n",
		"empty repo":            "  repos: [\"\"]\n",
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			body := "stack: go\nunits:\n  - dir: go\nscan:\n" + line
			if _, err := Load(writeConfig(t, body)); err == nil || !strings.Contains(err.Error(), "scan") {
				t.Fatalf("want a scan validation error, got %v", err)
			}
		})
	}
}

// TestChecksNamed returns the named checks in plan order at any tier, and
// ignores names the config does not define.
func TestChecksNamed(t *testing.T) {
	cfg, err := Load(writeConfig(t, scanYAML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var got []string
	for _, c := range ChecksNamed(cfg, []string{"guard", "lint", "deadcode"}) {
		got = append(got, c.Name())
	}
	if want := []string{"lint", "guard"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ChecksNamed = %v, want %v", got, want)
	}
}
