package langpolicy

import "testing"

const goRepo = `
schema_version = 1
[[primary]]
language = "go"
[[sanctioned]]
language = "shell"
role = "ci-glue"
paths = ["scripts/**", "gitflow/**"]
reason = "CI runners invoke shell"
[[frozen]]
path = "provenance/published-scoring/**"
reason = "sealed provenance"
[[exception]]
path = "bench/ladder-b/score.py"
language = "python"
justification = "reproduces published bench results"
`

const polyglotRepo = `
schema_version = 1
[[primary]]
language = "typescript"
paths = ["frontend/**"]
[[primary]]
language = "python"
paths = ["backend/**"]
`

func mustParse(t *testing.T, s string) *Policy {
	t.Helper()
	p, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return p
}

func TestParseRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"bad schema version":         "schema_version = 2\n[[primary]]\nlanguage = \"go\"\n",
		"no primary":                 "schema_version = 1\n",
		"bad role":                   "schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[sanctioned]]\nlanguage=\"shell\"\nrole=\"glue\"\npaths=[\"x/**\"]\nreason=\"r\"\n",
		"exception no justification": "schema_version = 1\n[[primary]]\nlanguage=\"go\"\n[[exception]]\npath=\"a.py\"\nlanguage=\"python\"\n",
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: expected parse error, got nil", name)
		}
	}
}

func TestCheck(t *testing.T) {
	goP := mustParse(t, goRepo)
	polyP := mustParse(t, polyglotRepo)

	cases := []struct {
		name string
		pol  *Policy
		file File
		want Verdict // -1 means "no finding (OK)"
	}{
		{"go file in go repo", goP, File{"internal/x/a.go", Added}, -1},
		{"new python in go repo fails", goP, File{"internal/x/tool.py", Added}, Breach},
		{"modified python in go repo advisory", goP, File{"internal/x/tool.py", Modified}, Advisory},
		{"shell in ci-glue path ok", goP, File{"scripts/deploy.sh", Added}, -1},
		{"shell outside ci-glue fails", goP, File{"internal/x/run.sh", Added}, Breach},
		{"existing frozen file ok", goP, File{"provenance/published-scoring/s/score.py", Modified}, -1},
		{"new frozen file fails", goP, File{"provenance/published-scoring/s/new.py", Added}, FrozenViolation},
		{"rename into frozen tree seals it", goP, File{"provenance/published-scoring/s/score.py", Renamed}, -1},
		{"rename of python to a non-frozen path still breaches", goP, File{"internal/x/moved.py", Renamed}, Breach},
		{"exception path ok", goP, File{"bench/ladder-b/score.py", Added}, -1},
		{"markdown ignored", goP, File{"docs/README.md", Added}, -1},
		{"json data ignored", goP, File{"internal/x/fixture.json", Added}, -1},
		{"ts in frontend ok", polyP, File{"frontend/src/app.tsx", Added}, -1},
		{"python in backend ok", polyP, File{"backend/src/main.py", Added}, -1},
		{"python in frontend fails", polyP, File{"frontend/src/hack.py", Added}, Breach},
		{"go anywhere in polyglot fails", polyP, File{"backend/x.go", Added}, Breach},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.pol.Check([]File{tc.file})
			if tc.want == -1 {
				if len(got) != 0 {
					t.Fatalf("want OK, got finding: %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("want one finding, got %d: %+v", len(got), got)
			}
			if got[0].Verdict != tc.want {
				t.Fatalf("verdict = %v, want %v (reason: %s)", got[0].Verdict, tc.want, got[0].Reason)
			}
		})
	}
}

func TestConfigFileExclusion(t *testing.T) {
	tsRepo := mustParse(t, "schema_version = 1\n[[primary]]\nlanguage = \"typescript\"\n")
	// A JS config file in a TS repo must not flag, though .js is a code language.
	for _, cfg := range []string{"eslint.config.js", "next.config.mjs", ".prettierrc.cjs", "vite.config.ts", "packages/web/vitest.config.ts"} {
		if got := tsRepo.Check([]File{{cfg, Added}}); len(got) != 0 {
			t.Errorf("%s should be config, got breach: %+v", cfg, got)
		}
	}
	// A real .js source file in a TS repo IS a breach.
	if got := tsRepo.Check([]File{{"src/util.js", Added}}); len(got) != 1 || got[0].Verdict != Breach {
		t.Errorf("src/util.js should breach, got %+v", got)
	}
}

func TestLanguageOf(t *testing.T) {
	cases := map[string]string{
		"a.go": "go", "b.py": "python", "c.tsx": "typescript",
		"d.rs": "rust", "e.gd": "gdscript", "f.sh": "shell",
		"g.md": "", "h.json": "", "i.toml": "", "noext": "",
	}
	for path, want := range cases {
		if got := LanguageOf(path); got != want {
			t.Errorf("LanguageOf(%q) = %q, want %q", path, got, want)
		}
	}
}
