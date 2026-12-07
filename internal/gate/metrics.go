package gate

import (
	"regexp"
	"strconv"
)

// Run metrics parsed from check output.
//
// The coverage total and the mutation score live only in their checks'
// Output text. corpos-gate's last-run.json summary carries them so a tool
// that records every gate run (a merge-gate trend, a dashboard) reads two
// numbers instead of parsing logs. Any other reader parses with
// ExtractMetrics too, so the sources cannot drift apart.
var (
	coverageRE = regexp.MustCompile(`coverage ([0-9]+(?:\.[0-9]+)?)%`)
	mutationRE = regexp.MustCompile(`mutation score is ([0-9]+(?:\.[0-9]+)?)`)
)

// ExtractMetrics parses the coverage percentage and the mutation score out of
// the "coverage" and "mutation" checks' output. A metric whose check did not
// run, was skipped, or printed no parseable value is -1.
func ExtractMetrics(results []Result) (coverage, mutation float64) {
	coverage, mutation = -1, -1
	for _, r := range results {
		if r.Skipped {
			continue
		}
		switch r.Name {
		case "coverage":
			if v, ok := parseFirstFloat(coverageRE, r.Output); ok {
				coverage = v
			}
		case "mutation":
			if v, ok := parseFirstFloat(mutationRE, r.Output); ok {
				mutation = v
			}
		}
	}
	return coverage, mutation
}

// parseFirstFloat returns the first capture group of re in s parsed as a
// float, or (0, false) when there is no match or it does not parse.
func parseFirstFloat(re *regexp.Regexp, s string) (float64, bool) {
	m := re.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
