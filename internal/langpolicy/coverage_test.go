package langpolicy

import (
	"strings"
	"testing"
)

// TestParseMalformedTOML covers the toml.Unmarshal error path in Parse: a
// value whose type does not match the struct field is a decode failure, not a
// validation failure, so it must surface wrapped as "parse language policy".
func TestParseMalformedTOML(t *testing.T) {
	// schema_version is an int field; a string value is a decode-time error.
	_, err := Parse([]byte(`schema_version = "one"`))
	if err == nil {
		t.Fatal("expected a decode error for a string schema_version, got nil")
	}
	if !strings.Contains(err.Error(), "parse language policy") {
		t.Errorf("error = %q, want it wrapped with %q", err.Error(), "parse language policy")
	}
}

// TestValidateRejections covers every remaining required-field guard in
// validate(): an empty value in each section must reject with an error that
// names the offending section, so the author can locate the fix.
func TestValidateRejections(t *testing.T) {
	cases := map[string]struct {
		src  string
		want string // substring the error must contain
	}{
		"primary missing language": {
			"schema_version = 1\n[[primary]]\npaths = [\"x/**\"]\n",
			"primary 0: language is required",
		},
		"sanctioned missing language": {
			"schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[sanctioned]]\nrole=\"ci-glue\"\npaths=[\"x/**\"]\nreason=\"r\"\n",
			"sanctioned 0: language is required",
		},
		"sanctioned missing paths": {
			"schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[sanctioned]]\nlanguage=\"shell\"\nrole=\"ci-glue\"\nreason=\"r\"\n",
			"paths is required",
		},
		"sanctioned missing reason": {
			"schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[sanctioned]]\nlanguage=\"shell\"\nrole=\"ci-glue\"\npaths=[\"x/**\"]\n",
			"reason is required",
		},
		"frozen missing path": {
			"schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[frozen]]\nreason=\"r\"\n",
			"frozen 0: path is required",
		},
		"frozen missing reason": {
			"schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[frozen]]\npath=\"p/**\"\n",
			"reason is required",
		},
		"exception missing path": {
			"schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[exception]]\nlanguage=\"python\"\njustification=\"j\"\n",
			"exception 0: path is required",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src))
			if err == nil {
				t.Fatalf("expected a validation error, got nil")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.want)
			}
		})
	}
}

// TestConfigFileGenericSuffix covers the general *.config.{js,ts,mjs,cjs}
// branch of isConfigFile — a tooling-config basename NOT in the explicit
// configBases table. These must not flag in a TypeScript repo though their
// extension is a code language.
func TestConfigFileGenericSuffix(t *testing.T) {
	tsRepo := mustParse(t, "schema_version = 1\n[[primary]]\nlanguage = \"typescript\"\n")
	// None of these basenames appear in configBases, so they only pass through
	// the generic suffix guard, not the exact-match table.
	for _, cfg := range []string{"drizzle.config.ts", "svgo.config.js", "uno.config.mjs", "knip.config.cjs"} {
		if got := tsRepo.Check([]File{{cfg, Added}}); len(got) != 0 {
			t.Errorf("%s should be treated as config, got finding: %+v", cfg, got)
		}
	}
}

// TestParseNameStatusSkipsShortLine covers the len(fields) < 2 guard: a
// non-empty line that does not have both a status and a path is skipped, not
// mis-parsed into a zero-path File.
func TestParseNameStatusSkipsShortLine(t *testing.T) {
	// The bare "A" line has a status column but no path — it has only one field,
	// so the len(fields) < 2 guard must drop it rather than emit a File with a
	// status column mistaken for a path. The two real lines survive.
	out := "A\nM\tscripts/deploy.sh\nA\tinternal/x/a.go\n"
	got := ParseNameStatus(out)
	want := []File{
		{"scripts/deploy.sh", Modified},
		{"internal/x/a.go", Added},
	}
	requireFiles(t, got, want) // the bare status line is dropped
}

// TestCheckUngovernedBreach covers the !governed reason branch in checkOne: in
// a polyglot repo with only scoped primaries, a code file outside every
// primary's paths breaches with the "lives outside every declared primary
// component" reason, distinct from the in-component wrong-language reason.
func TestCheckUngovernedBreach(t *testing.T) {
	polyP := mustParse(t, polyglotRepo)
	// tools/build.py is python but sits outside both frontend/** and backend/**.
	got := polyP.Check([]File{{"tools/build.py", Added}})
	if len(got) != 1 {
		t.Fatalf("want one finding, got %d: %+v", len(got), got)
	}
	if got[0].Verdict != Breach {
		t.Fatalf("verdict = %v, want Breach", got[0].Verdict)
	}
	if !strings.Contains(got[0].Reason, "outside every declared primary component") {
		t.Errorf("reason = %q, want the ungoverned-file reason", got[0].Reason)
	}
}
