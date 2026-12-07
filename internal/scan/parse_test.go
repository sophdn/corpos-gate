package scan

import (
	"reflect"
	"testing"
)

func TestParseChurn(t *testing.T) {
	out := "\ngo/a.go\ngo/b.go\n\ngo/a.go\nREADME.md\n"
	got := parseChurn(out)
	want := map[string]int{"go/a.go": 2, "go/b.go": 1, "README.md": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseChurn = %v, want %v", got, want)
	}
}

func TestParseGocognitKeepsTheMaxPerFile(t *testing.T) {
	out := `[
	 {"PkgName":"p","FuncName":"A","Complexity":30,"Pos":{"Filename":"internal/p/a.go","Line":10}},
	 {"PkgName":"p","FuncName":"B","Complexity":7,"Pos":{"Filename":"internal/p/a.go","Line":40}},
	 {"PkgName":"q","FuncName":"C","Complexity":3,"Pos":{"Filename":"cmd/q/main.go","Line":5}}
	]`
	got, err := parseGocognit([]byte(out), "go")
	if err != nil {
		t.Fatalf("parseGocognit: %v", err)
	}
	want := map[string]int{"go/internal/p/a.go": 30, "go/cmd/q/main.go": 3}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseGocognit = %v, want %v", got, want)
	}
}

func TestParseGocognitRejectsBadJSON(t *testing.T) {
	if _, err := parseGocognit([]byte("go: downloading x"), "."); err == nil {
		t.Fatal("want an error for non-JSON output")
	}
}

func TestParseESLint(t *testing.T) {
	out := `[
	 {"filePath":"/repo/src/a.ts","messages":[
	   {"ruleId":"sonarjs/cognitive-complexity","severity":2,"line":3,"column":10,"message":"Refactor this function to reduce its Cognitive Complexity from 18 to the 0 allowed."},
	   {"ruleId":"sonarjs/cognitive-complexity","severity":2,"line":30,"column":10,"message":"Refactor this function to reduce its Cognitive Complexity from 4 to the 0 allowed."},
	   {"ruleId":"no-debugger","severity":2,"line":8,"column":1,"message":"Unexpected 'debugger' statement."},
	   {"ruleId":"dot-notation","severity":1,"line":9,"column":1,"message":"use dot notation"}
	 ]},
	 {"filePath":"/repo/src/b.ts","messages":[]}
	]`
	cx, findings, err := parseESLint([]byte(out), "/repo", 15)
	if err != nil {
		t.Fatalf("parseESLint: %v", err)
	}
	if want := map[string]int{"src/a.ts": 18}; !reflect.DeepEqual(cx, want) {
		t.Fatalf("complexity = %v, want %v", cx, want)
	}
	want := []Finding{
		{File: "src/a.ts", Line: 3, Tool: "eslint", Rule: "sonarjs/cognitive-complexity", Severity: SeverityError,
			Message: "Cognitive Complexity 18 is over the limit of 15"},
		{File: "src/a.ts", Line: 8, Tool: "eslint", Rule: "no-debugger", Severity: SeverityError,
			Message: "Unexpected 'debugger' statement."},
	}
	if !reflect.DeepEqual(findings, want) {
		t.Fatalf("findings = %+v, want %+v", findings, want)
	}
}

func TestParseLocations(t *testing.T) {
	tracked := map[string]bool{"go/internal/a.go": true, "scripts/x.sh": true}
	out := "go: downloading golang.org/x/tools v0.50.0\n" +
		"internal/a.go:12:3: unreachable func: Old\n" +
		"/repo/go/internal/a.go:40:2: Potential nil panic detected\n" +
		"scripts/x.sh:7: SC2086 double quote to prevent globbing\n" +
		"3 unreachable function(s) outside the exemptions\n"
	got := parseLocations(out, "deadcode", "/repo", []string{"go"}, tracked)
	want := []Finding{
		{File: "go/internal/a.go", Line: 12, Tool: "deadcode", Severity: SeverityError, Message: "unreachable func: Old"},
		{File: "go/internal/a.go", Line: 40, Tool: "deadcode", Severity: SeverityError, Message: "Potential nil panic detected"},
		{File: "scripts/x.sh", Line: 7, Tool: "deadcode", Severity: SeverityError, Message: "SC2086 double quote to prevent globbing"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseLocations = %+v, want %+v", got, want)
	}
}

func TestParseJscpd(t *testing.T) {
	out := `{"duplicates":[
	  {"format":"go","lines":12,"tokens":105,
	   "firstFile":{"name":"/dev/beta/cmd/a.go","start":18,"end":29},
	   "secondFile":{"name":"/dev/alpha/go/b.go","start":3,"end":14}},
	  {"format":"go","lines":9,"tokens":60,
	   "firstFile":{"name":"/elsewhere/x.go","start":1,"end":9},
	   "secondFile":{"name":"/dev/alpha/go/b.go","start":1,"end":9}}
	],"statistics":{"total":{"clones":2}}}`
	repos := []Repo{{Name: "beta", Path: "/dev/beta"}, {Name: "alpha", Path: "/dev/alpha"}}
	got, err := parseJscpd([]byte(out), repos)
	if err != nil {
		t.Fatalf("parseJscpd: %v", err)
	}
	want := []Clone{{
		First:  Location{Repo: "beta", File: "cmd/a.go", Start: 18, End: 29},
		Second: Location{Repo: "alpha", File: "go/b.go", Start: 3, End: 14},
		Lines:  12, Tokens: 105, Format: "go",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseJscpd = %+v, want %+v", got, want)
	}
}
