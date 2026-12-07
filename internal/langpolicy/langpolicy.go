package langpolicy

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Policy is a parsed .language-policy.toml.
type Policy struct {
	SchemaVersion int          `toml:"schema_version"`
	Primary       []Primary    `toml:"primary"`
	Sanctioned    []Sanctioned `toml:"sanctioned"`
	Frozen        []Frozen     `toml:"frozen"`
	Exception     []Exception  `toml:"exception"`
}

// Primary is one primary language and the paths it governs. Empty Paths → the
// whole repo. Two or more Primary entries declare a polyglot repo; there is no
// cap on the count.
type Primary struct {
	Language string   `toml:"language"`
	Paths    []string `toml:"paths"`
}

// Sanctioned is a capability/platform carve-out: a secondary language allowed
// only where the primary cannot serve, confined to Paths.
type Sanctioned struct {
	Language string   `toml:"language"`
	Role     string   `toml:"role"`
	Paths    []string `toml:"paths"`
	Reason   string   `toml:"reason"`
}

// Frozen is a sealed provenance tree. Existing files pass; a newly-added file
// under Path is a breach.
type Frozen struct {
	Path   string `toml:"path"`
	Reason string `toml:"reason"`
}

// Exception is a specific kept file the primary language could serve, allowed
// for a recorded Justification (holds the reproducibility case).
type Exception struct {
	Path          string `toml:"path"`
	Language      string `toml:"language"`
	Justification string `toml:"justification"`
}

// The sanctioned roles. There are exactly three capability/platform roles.
var validRoles = map[string]bool{
	"split-component": true,
	"notebook":        true,
	"ci-glue":         true,
}

// Parse decodes a .language-policy.toml and validates it.
func Parse(data []byte) (*Policy, error) {
	var p Policy
	if err := toml.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("parse language policy: %w", err)
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

func (p *Policy) validate() error {
	if p.SchemaVersion != 1 {
		return fmt.Errorf("language policy: schema_version must be 1, got %d", p.SchemaVersion)
	}
	if len(p.Primary) == 0 {
		return fmt.Errorf("language policy: at least one [[primary]] is required")
	}
	for i, pr := range p.Primary {
		if pr.Language == "" {
			return fmt.Errorf("language policy: primary %d: language is required", i)
		}
	}
	for i, s := range p.Sanctioned {
		if s.Language == "" {
			return fmt.Errorf("language policy: sanctioned %d: language is required", i)
		}
		if !validRoles[s.Role] {
			return fmt.Errorf("language policy: sanctioned %d (%s): role must be split-component, notebook, or ci-glue, got %q", i, s.Language, s.Role)
		}
		if len(s.Paths) == 0 {
			return fmt.Errorf("language policy: sanctioned %d (%s): paths is required", i, s.Language)
		}
		if s.Reason == "" {
			return fmt.Errorf("language policy: sanctioned %d (%s): reason is required", i, s.Language)
		}
	}
	for i, f := range p.Frozen {
		if f.Path == "" {
			return fmt.Errorf("language policy: frozen %d: path is required", i)
		}
		if f.Reason == "" {
			return fmt.Errorf("language policy: frozen %d (%s): reason is required", i, f.Path)
		}
	}
	for i, e := range p.Exception {
		if e.Path == "" {
			return fmt.Errorf("language policy: exception %d: path is required", i)
		}
		if e.Justification == "" {
			return fmt.Errorf("language policy: exception %d (%s): justification is required", i, e.Path)
		}
	}
	return nil
}

// Status is a file's git status in the change set under check.
type Status int

const (
	// Added is a newly-added file (git status A). A new breach hard-fails.
	Added Status = iota
	// Modified is an edit to an existing file (git status M). A breach here is
	// advisory (grandfathered) until the repo is remediated.
	Modified
	// Renamed is a file moved from a tracked source (git status R, with rename
	// detection on). It is NOT new content — its source already existed in the
	// repo — so a rename INTO a sealed frozen tree is the blessed way to lay down
	// the initial seal (relocating an existing published scorer, not adding new
	// drift). Outside a frozen tree a Renamed secondary-language file is still a
	// Breach: moving a file to a path where it is not the primary language is the
	// same drift a new file there would be.
	Renamed
)

// File is one committed file under check.
type File struct {
	Path   string
	Status Status
}

// Verdict is the outcome for one file.
type Verdict int

const (
	// OK — the file is allowed.
	OK Verdict = iota
	// Breach — a new secondary-language file outside every carve-out. Hard-fail.
	Breach
	// Advisory — a breach on a pre-existing (modified) file. Warn, do not fail.
	Advisory
	// FrozenViolation — a newly-added file under a sealed frozen tree. Hard-fail.
	FrozenViolation
)

// Finding is a non-OK verdict for one file, with a human reason.
type Finding struct {
	Path     string
	Language string
	Verdict  Verdict
	Reason   string
}

// Check evaluates every file against the policy and returns the findings (only
// the non-OK ones). A file whose extension is not a code language, or that is a
// tooling config file, is never a breach.
func (p *Policy) Check(files []File) []Finding {
	var findings []Finding
	for _, f := range files {
		if v := p.checkOne(f); v != nil {
			findings = append(findings, *v)
		}
	}
	return findings
}

func (p *Policy) checkOne(f File) *Finding {
	if isConfigFile(f.Path) {
		return nil
	}
	lang := LanguageOf(f.Path)
	if lang == "" {
		return nil // not a code language (config, markdown, data)
	}

	// Frozen trees are evaluated first: a file under a sealed tree is allowed if
	// it already existed OR was moved in from a tracked source (a seal), and a
	// breach only if it is a genuinely new file (Added). A rename into the tree is
	// how the initial seal is laid down: relocating an existing scorer, not adding
	// new content.
	for _, fr := range p.Frozen {
		if matchPath(fr.Path, f.Path) {
			if f.Status == Added {
				return &Finding{f.Path, lang, FrozenViolation,
					fmt.Sprintf("new file added under sealed frozen tree %q (%s)", fr.Path, fr.Reason)}
			}
			return nil
		}
	}

	// A governing primary whose language matches allows the file.
	governed := false
	for _, pr := range p.Primary {
		if primaryGoverns(pr, f.Path) {
			governed = true
			if pr.Language == lang {
				return nil
			}
		}
	}

	// A sanctioned carve-out for this language whose paths contain the file.
	for _, s := range p.Sanctioned {
		if s.Language == lang && anyMatch(s.Paths, f.Path) {
			return nil
		}
	}

	// A recorded exception for this exact path.
	for _, e := range p.Exception {
		if matchPath(e.Path, f.Path) {
			return nil
		}
	}

	// Breach. New files hard-fail; edits to pre-existing files are advisory.
	verdict := Breach
	if f.Status == Modified {
		verdict = Advisory
	}
	reason := fmt.Sprintf("%s file is not the primary language here and no carve-out covers it", lang)
	if !governed {
		reason = fmt.Sprintf("%s file lives outside every declared primary component", lang)
	}
	return &Finding{f.Path, lang, verdict, reason}
}

// primaryGoverns reports whether a primary governs path: an unscoped primary
// (no Paths) governs the whole repo; a scoped one governs its globs.
func primaryGoverns(pr Primary, path string) bool {
	if len(pr.Paths) == 0 {
		return true
	}
	return anyMatch(pr.Paths, path)
}

func anyMatch(globs []string, path string) bool {
	for _, g := range globs {
		if matchPath(g, path) {
			return true
		}
	}
	return false
}

// matchPath matches a glob against a repo-relative path. A pattern ending in
// "/**" matches that directory subtree; otherwise filepath.Match is used, and a
// bare "*" segment does not cross a "/". This mirrors the gate's Rule.Paths
// glob semantics.
func matchPath(pattern, path string) bool {
	if strings.HasSuffix(pattern, "/**") {
		prefix := strings.TrimSuffix(pattern, "/**")
		return path == prefix || strings.HasPrefix(path, prefix+"/")
	}
	ok, err := filepath.Match(pattern, path)
	return err == nil && ok
}
