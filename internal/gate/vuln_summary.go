package gate

import (
	"fmt"
	"strconv"
	"strings"
)

// goVulnFailSummary reads govulncheck's text output and returns a one-line
// summary that says what to do, or "" when the output holds no recognizable
// reachable finding (the raw output then stands alone).
//
// The common failure is not a code change at all: Go ships a security patch
// release, the vuln DB learns of it, and every commit in every repo pinned to
// the older toolchain goes red, docs-only commits included, while the wall of
// CVE traces hides the one-line fix. So when every reachable finding is in the
// standard library and has a fixed release, the summary names the toolchain
// line to set. Module findings are named apart, since a toolchain bump does
// not fix them.
//
// Only "=== Symbol Results ===" counts: those findings are reachable from the
// code and are what make govulncheck exit 3. Package and Module Results are
// informational.
func goVulnFailSummary(out string) string {
	var (
		stdFixed   []string // IDs of stdlib findings with a fixed Go release
		stdUnfixed []string // IDs of stdlib findings with none yet
		modIDs     []string // IDs of findings in required modules
		bump       string   // the highest Go release that fixes every stdlib finding
	)
	inSymbols := false
	var id, fixed string
	stdlib, module := false, false
	flush := func() {
		switch {
		case id == "":
		case module:
			modIDs = append(modIDs, id)
		case stdlib && fixed != "":
			stdFixed = append(stdFixed, id)
			if bump == "" || goVersionLess(bump, fixed) {
				bump = fixed
			}
		case stdlib:
			stdUnfixed = append(stdUnfixed, id)
		}
		id, fixed, stdlib, module = "", "", false, false
	}
	for _, line := range strings.Split(ansiEscape.ReplaceAllString(out, ""), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "=== ") {
			flush()
			inSymbols = trimmed == "=== Symbol Results ==="
			continue
		}
		if !inSymbols {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "Vulnerability #"):
			flush()
			if _, after, ok := strings.Cut(trimmed, ": "); ok {
				id = strings.TrimSpace(after)
			}
		case trimmed == "Standard library":
			stdlib = true
		case strings.HasPrefix(trimmed, "Module:"):
			module = true
		case strings.HasPrefix(trimmed, "Fixed in:"):
			if i := strings.LastIndexByte(trimmed, '@'); i >= 0 && strings.HasPrefix(trimmed[i+1:], "go") {
				fixed = trimmed[i+1:]
			}
		}
	}
	flush()

	total := len(stdFixed) + len(stdUnfixed) + len(modIDs)
	if total == 0 {
		return ""
	}
	if len(stdUnfixed) == 0 && len(modIDs) == 0 {
		return fmt.Sprintf("vuln — the Go toolchain is behind: %s fixed in %s; set `toolchain %s` (or later) in go.mod",
			strings.Join(capList(stdFixed, 5), ", "), bump, bump)
	}
	var parts []string
	if len(stdFixed) > 0 {
		parts = append(parts, fmt.Sprintf("%d in the standard library (set `toolchain %s` or later in go.mod)", len(stdFixed), bump))
	}
	if len(stdUnfixed) > 0 {
		parts = append(parts, fmt.Sprintf("%d in the standard library with no fixed Go release yet", len(stdUnfixed)))
	}
	if len(modIDs) > 0 {
		parts = append(parts, fmt.Sprintf("%d in modules (%s; upgrade them)", len(modIDs), strings.Join(capList(modIDs, 3), ", ")))
	}
	return fmt.Sprintf("vuln — %d reachable finding(s): %s", total, strings.Join(parts, "; "))
}

// goVersionLess compares two Go release names ("go1.26.9" < "go1.26.10")
// numerically, part by part. A part that does not parse compares as 0.
func goVersionLess(a, b string) bool {
	pa := strings.Split(strings.TrimPrefix(a, "go"), ".")
	pb := strings.Split(strings.TrimPrefix(b, "go"), ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// capList returns items, or its first max entries plus a "+N more" marker when
// there are more.
func capList(items []string, max int) []string {
	if len(items) <= max {
		return items
	}
	out := append([]string(nil), items[:max]...)
	return append(out, fmt.Sprintf("+%d more", len(items)-max))
}
