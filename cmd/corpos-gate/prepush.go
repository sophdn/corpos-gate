package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// cmdPrePush handles `corpos-gate pre-push`, the one tested body a repo's
// pre-push hook execs, so the stdin-parsing logic lives in Go with tests
// rather than as a shell snippet copied into every hook. A hook is one line:
//
//	exec corpos-gate pre-push "$@"
//
// git invokes a pre-push hook as `pre-push <remote-name> <remote-url>` and feeds
// one "<local ref> <local sha> <remote ref> <remote sha>" line per pushed ref on
// stdin. The subcommand:
//
//  1. Skips the gate when EVERY pushed ref is a deletion (all-zeros local sha).
//     A delete-only push introduces no commits, so there is nothing to gate, and
//     running the gate would block deleting a merged branch while the tree
//     carries an unrelated failure. A mixed push still gates.
//  2. Refuses a push whose remote URL contains a --refuse-remote pattern (for
//     example a public mirror that only a scrubbing CI job may publish to). A
//     delete-only push to that remote is still allowed by rule 1.
//  3. Otherwise runs the pre-push tier, exactly as `corpos-gate run
//     --tier=pre-push` would, forwarding --config and --skip.
func cmdPrePush(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pre-push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to gate.yml (default: found by walking up / git root)")
	skipStr := fs.String("skip", "", "comma-separated check names to omit (e.g. vuln)")
	refuse := fs.String("refuse-remote", "", "comma-separated substrings; refuse a non-delete push to a remote URL containing any of them")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// Positional args are git's <remote-name> <remote-url>; both are optional so
	// the subcommand also runs by hand.
	pos := fs.Args()
	if len(pos) > 2 {
		fmt.Fprintf(stderr, "corpos-gate pre-push: expected at most <remote-name> <remote-url>, got %d args\n", len(pos))
		return 2
	}
	remoteURL := ""
	if len(pos) == 2 {
		remoteURL = pos[1]
	}

	sawRef, deleteOnly, err := scanPushedRefs(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "corpos-gate pre-push: read pushed refs: %v\n", err)
		return 1
	}
	if sawRef && deleteOnly {
		fmt.Fprintln(stdout, "corpos-gate: delete-only push — skipping the gate (no commits to validate).")
		return 0
	}

	if pat := matchRefusedRemote(remoteURL, *refuse); pat != "" {
		fmt.Fprintf(stderr, "corpos-gate pre-push: REFUSED — this repo does not allow a direct push to %s (matched %q).\n", remoteURL, pat)
		fmt.Fprintln(stderr, "  That remote is published only by its CI job. Push to origin instead; a branch")
		fmt.Fprintln(stderr, "  DELETE on that remote is still allowed.")
		return 1
	}

	runArgs := []string{"--tier=pre-push"}
	if *configPath != "" {
		runArgs = append(runArgs, "--config="+*configPath)
	}
	if *skipStr != "" {
		runArgs = append(runArgs, "--skip="+*skipStr)
	}
	return cmdRun(runArgs, stdout, stderr)
}

// scanPushedRefs reads git's pre-push stdin. It reports whether any ref line was
// seen and whether every seen ref is a deletion. A nil reader or an interactive
// terminal (a hand invocation) counts as no refs, so the gate runs.
func scanPushedRefs(stdin io.Reader) (sawRef, deleteOnly bool, err error) {
	if stdin == nil || isTerminal(stdin) {
		return false, false, nil
	}
	deleteOnly = true
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		sawRef = true
		if strings.Trim(fields[1], "0") != "" {
			deleteOnly = false
		}
	}
	if err := sc.Err(); err != nil {
		return false, false, err
	}
	return sawRef, sawRef && deleteOnly, nil
}

// matchRefusedRemote returns the first comma-separated pattern contained in url,
// or "" when none matches or either side is empty.
func matchRefusedRemote(url, patterns string) string {
	if url == "" {
		return ""
	}
	for _, p := range strings.Split(patterns, ",") {
		p = strings.TrimSpace(p)
		if p != "" && strings.Contains(url, p) {
			return p
		}
	}
	return ""
}

// isTerminal reports whether r is an interactive character device.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}
