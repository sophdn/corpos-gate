package gate

import (
	"reflect"
	"strings"
	"testing"
)

// loadChecks loads a gate.yml of the given stack whose checks: block is body
// (already indented two spaces per entry).
func loadChecks(t *testing.T, stack, body string) error {
	t.Helper()
	_, err := Load(writeConfig(t, "stack: "+stack+"\nunits:\n  - dir: x\nchecks:\n"+body))
	return err
}

// TestLoadRejectsFieldTheCheckIgnores: a per-check key on a check that never
// reads it (`lint: {race: true}`) used to load and silently do nothing. Load
// now rejects it, naming the key.
func TestLoadRejectsFieldTheCheckIgnores(t *testing.T) {
	cases := []struct{ name, stack, body, field string }{
		{"lint race", "go", "  lint: { enabled: true, tier: pre-commit, race: true }\n", "race"},
		{"go coverage thresholds", "go", "  coverage: { enabled: true, tier: pre-push, thresholds: { lines: 5 } }\n", "thresholds"},
		{"go coverage runner", "go", "  coverage: { enabled: true, tier: pre-push, runner: jest }\n", "runner"},
		{"go test scope", "go", "  test: { enabled: true, tier: pre-push, scope: ./... }\n", "scope"},
		{"go vuln golangci", "go", "  vuln: { enabled: true, tier: pre-push, golangci_version: v2.0.0 }\n", "golangci_version"},
		{"go mutation floor", "go", "  mutation: { enabled: false, tier: ci, floor: 50 }\n", "floor"},
		{"go deadcode report_only", "go", "  deadcode: { enabled: true, tier: pre-commit, deadcode_version: v1, report_only: true }\n", "report_only"},
		{"go format exclude", "go", "  format: { enabled: true, tier: pre-commit, exclude: [a] }\n", "exclude"},
		{"go test test_env", "go", "  test: { enabled: true, tier: pre-push, test_env: { A: b } }\n", "test_env"},
		{"ts coverage floor", "ts", "  coverage: { enabled: true, tier: pre-push, floor: 50 }\n", "floor"},
		{"ts coverage race", "ts", "  coverage: { enabled: true, tier: pre-push, race: true }\n", "race"},
		{"py coverage thresholds", "py", "  coverage: { enabled: true, tier: pre-push, thresholds: { lines: 5 } }\n", "thresholds"},
		{"py coverage package_floor", "py", "  coverage: { enabled: true, tier: pre-push, package_floor: 90 }\n", "package_floor"},
		{"shell-stack coverage scope", "shell", "  coverage: { enabled: false, tier: pre-push, scope: ./... }\n", "scope"},
		{"secrets exclude", "go", "  secrets: { enabled: true, tier: pre-commit, exclude: [a] }\n", "exclude"},
		{"shell denylist", "go", "  shell: { enabled: true, tier: pre-commit, denylist: .x }\n", "denylist"},
		{"gate-tamper exemptions", "go", "  gate-tamper: { enabled: true, tier: pre-commit, exemptions: [ { path: a, reason: b } ] }\n", "exemptions"},
	}
	for _, tc := range cases {
		err := loadChecks(t, tc.stack, tc.body)
		if err == nil {
			t.Errorf("%s: expected Load to reject %s", tc.name, tc.field)
			continue
		}
		if !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: error should name the field %q, got: %v", tc.name, tc.field, err)
		}
	}
}

// TestLoadAcceptsFieldsTheCheckReads covers every per-check key on a check
// that does read it, in the shapes real gate.yml files use.
func TestLoadAcceptsFieldsTheCheckReads(t *testing.T) {
	cases := []struct{ name, stack, body string }{
		{"go suite", "go", `  lint: { enabled: true, tier: pre-commit, golangci_version: v2.14.0 }
  deadcode: { enabled: true, tier: pre-commit, deadcode_version: v0.50.0, exemptions: [ { path: internal/x, reason: r } ] }
  nilaway: { enabled: true, tier: pre-commit, nilaway_version: v0, report_only: true, exemptions: [ { path: internal/y, reason: r } ] }
  test: { enabled: true, tier: pre-push, race: true }
  coverage: { enabled: true, tier: pre-commit, changed_scope: true, race: true, floor: 95, package_floor: 95, scope: "./...", package_floor_exemptions: [ { package: m/a, floor: 90, reason: r } ], always_include: [./internal/guard], test_timeout: 30m, test_env: { LIB: x } }
  vuln: { enabled: true, tier: pre-push, govulncheck_version: v1.3.0 }
  mutation: { enabled: true, tier: ci, scope: "internal/a internal/b" }
  shell: { enabled: true, tier: pre-commit, exclude: ["bench/**"] }
  secrets: { enabled: true, tier: pre-commit, denylist: .pii }
`},
		{"ts coverage", "ts", "  coverage: { enabled: true, tier: pre-push, runner: vitest, thresholds: { statements: 69, lines: 73 } }\n"},
		{"py coverage", "py", "  coverage: { enabled: true, tier: pre-push, floor: 80, scope: src }\n"},
		{"shell stack, bare toggles", "shell", "  coverage: { enabled: false, tier: pre-push }\n  secrets: { enabled: true, tier: pre-commit }\n"},
	}
	for _, tc := range cases {
		if err := loadChecks(t, tc.stack, tc.body); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// TestLoadRejectsReasonlessPackageExemption: the package_floor_exemptions
// reason rule is a config rule, so Load enforces it rather than the coverage
// run discovering it after the whole suite has run.
func TestLoadRejectsReasonlessPackageExemption(t *testing.T) {
	err := loadChecks(t, "go", "  coverage: { enabled: true, tier: pre-push, package_floor: 95, package_floor_exemptions: [ { package: m/a, floor: 10 } ] }\n")
	if err == nil || !strings.Contains(err.Error(), "no reason") {
		t.Fatalf("expected a Load error naming the missing reason, got %v", err)
	}
}

// TestCheckFieldsCoverEveryCheckConfigKey keeps the per-check field table in
// step with CheckConfig: every yaml key but enabled/tier must be described,
// or a new field would be accepted on every check unchecked.
func TestCheckFieldsCoverEveryCheckConfigKey(t *testing.T) {
	described := map[string]bool{}
	for _, f := range checkConfigFields {
		described[f.key] = true
	}
	typ := reflect.TypeOf(CheckConfig{})
	for i := 0; i < typ.NumField(); i++ {
		key := strings.Split(typ.Field(i).Tag.Get("yaml"), ",")[0]
		if key == "enabled" || key == "tier" {
			continue
		}
		if !described[key] {
			t.Errorf("CheckConfig key %q is missing from checkConfigFields", key)
		}
	}
	for _, reads := range []map[string][]string{checkReads["go"], checkReads["ts"], checkReads["py"], gitCheckReads} {
		for check, keys := range reads {
			for _, k := range keys {
				if !described[k] {
					t.Errorf("check %q reads unknown key %q", check, k)
				}
			}
		}
	}
}

// TestEveryBuiltCheckIsKnown pins the vocabulary to what the adapters build:
// every name in an adapter's check order, and every stack-agnostic git check,
// must be accepted by Load. knownChecks derives from these slices, so a check
// added to an order slice is declarable without a second list to update.
func TestEveryBuiltCheckIsKnown(t *testing.T) {
	for _, order := range [][]string{goCheckOrder, tsCheckOrder, pyCheckOrder, gitCheckOrder} {
		for _, name := range order {
			if !knownChecks[name] {
				t.Errorf("check %q is built by an adapter but is not in knownChecks", name)
			}
		}
	}
	for _, name := range gitCheckOrder {
		if gitCheckBuilders[name] == nil {
			t.Errorf("git check %q has no builder", name)
		}
	}
}
