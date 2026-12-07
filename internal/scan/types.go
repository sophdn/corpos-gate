package scan

// Severity orders findings; a lower rank sorts first.
type Severity string

// The severities a finding can carry. An error is something a repo's gate
// would reject; a warning is advisory, such as duplicated code.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// rank is the sort order of a severity: errors before warnings.
func (s Severity) rank() int {
	if s == SeverityError {
		return 0
	}
	return 1
}

// Repo is one repository to scan: a short display name and its absolute path.
type Repo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Location is a line range in one repository's file.
type Location struct {
	Repo  string `json:"repo"`
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// Finding is one ranked report entry. File is repo-relative. Related is set
// for a duplication finding: the other copy.
type Finding struct {
	Repo     string    `json:"repo"`
	File     string    `json:"file"`
	Line     int       `json:"line"`
	Tool     string    `json:"tool"`
	Rule     string    `json:"rule,omitempty"`
	Severity Severity  `json:"severity"`
	Message  string    `json:"message"`
	Related  *Location `json:"related,omitempty"`
	Hotspot  int       `json:"hotspot"`
}

// Clone is one duplicated block jscpd found between two files.
type Clone struct {
	First  Location
	Second Location
	Lines  int
	Tokens int
	Format string
}

// Hotspot is one file's churn × complexity score.
type Hotspot struct {
	Repo       string `json:"repo"`
	File       string `json:"file"`
	Commits    int    `json:"commits"`
	Complexity int    `json:"complexity"`
	Score      int    `json:"score"`
}

// RepoSummary counts what the scan saw in one repository.
type RepoSummary struct {
	Name     string `json:"name"`
	Stack    string `json:"stack"`
	Files    int    `json:"files"`
	Findings int    `json:"findings"`
	// Notes records a source the scan could not use for this repo, such as
	// a missing gate.yml, so a quiet repo is not mistaken for a clean one.
	Notes []string `json:"notes,omitempty"`
}

// Report is the scan result written as JSON and rendered as Markdown.
type Report struct {
	GeneratedAt   string        `json:"generated_at"`
	ChurnMonths   int           `json:"churn_months"`
	Top           int           `json:"top"`
	Repos         []RepoSummary `json:"repos"`
	TotalFindings int           `json:"total_findings"`
	Clones        int           `json:"clones"`
	CrossRepo     int           `json:"cross_repo_clones"`
	Findings      []Finding     `json:"findings"`
	Hotspots      []Hotspot     `json:"hotspots"`
}
