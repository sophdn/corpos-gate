package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

const (
	zeroSHA = "0000000000000000000000000000000000000000"
	realSHA = "1111111111111111111111111111111111111111"
)

// prePushConfig has one pre-push custom check that FAILS, so a test can tell
// whether the subcommand ran the tier (exit 1) or skipped it (exit 0).
const prePushConfig = `stack: go
units:
  - dir: go
checks:
  format: { enabled: false, tier: pre-commit }
custom:
  - { name: push-gate, cmd: "false", tier: pre-push }
`

func runPrePush(t *testing.T, stdin string, args ...string) (code int, out, errOut string) {
	t.Helper()
	t.Setenv("CORPOS_GATE_LOCK_DIR", t.TempDir())
	cfg := writeGateYML(t, prePushConfig)
	var o, e bytes.Buffer
	argv := append([]string{"pre-push", "--config", cfg}, args...)
	code = runCLIIn(argv, strings.NewReader(stdin), &o, &e)
	return code, o.String(), e.String()
}

// TestPrePushDeleteOnlySkips pins the delete-only skip in its one Go home: a push
// whose every ref is a deletion runs no gate; anything else runs it.
func TestPrePushDeleteOnlySkips(t *testing.T) {
	cases := []struct {
		name     string
		stdin    string
		wantCode int
	}{
		{"delete-only", "(delete) " + zeroSHA + " refs/heads/gone " + realSHA + "\n", 0},
		{"two deletes", "(delete) " + zeroSHA + " refs/heads/a " + realSHA + "\n(delete) " + zeroSHA + " refs/heads/b " + realSHA + "\n", 0},
		{"normal push", "refs/heads/main " + realSHA + " refs/heads/main " + zeroSHA + "\n", 1},
		{"mixed push", "(delete) " + zeroSHA + " refs/heads/gone " + realSHA + "\nrefs/heads/main " + realSHA + " refs/heads/main " + zeroSHA + "\n", 1},
		{"no refs (hand run)", "", 1},
		{"blank and short lines only", "\n  \nonefield\n", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runPrePush(t, c.stdin, "origin", "https://example.invalid/r.git")
			if code != c.wantCode {
				t.Fatalf("exit = %d, want %d\nstdout=%s\nstderr=%s", code, c.wantCode, out, errOut)
			}
			skipped := strings.Contains(out, "delete-only push")
			if skipped != (c.wantCode == 0) {
				t.Errorf("skip message present = %v, want %v\n%s", skipped, c.wantCode == 0, out)
			}
		})
	}
}

// TestPrePushRefuseRemote pins the refused-remote guard (a public mirror):
// a non-delete push to a refused remote fails before the gate runs; a
// delete-only push to it is still allowed; other remotes are unaffected.
func TestPrePushRefuseRemote(t *testing.T) {
	push := "refs/heads/main " + realSHA + " refs/heads/main " + zeroSHA + "\n"
	del := "(delete) " + zeroSHA + " refs/heads/gone " + realSHA + "\n"

	code, _, errOut := runPrePush(t, push, "--refuse-remote", "github.com:,github.com/", "github", "git@github.com:me/r.git")
	if code != 1 || !strings.Contains(errOut, "REFUSED") {
		t.Fatalf("push to refused remote: exit=%d stderr=%s, want 1 + REFUSED", code, errOut)
	}
	if strings.Contains(errOut, "push-gate") {
		t.Error("refused push must not run the gate")
	}

	if code, out, _ := runPrePush(t, del, "--refuse-remote", "github.com/", "github", "https://github.com/me/r.git"); code != 0 || !strings.Contains(out, "delete-only") {
		t.Fatalf("delete-only push to refused remote: exit=%d, want 0 skip\n%s", code, out)
	}

	// Not refused: the tier runs (and its failing custom check fails it).
	if code, _, errOut := runPrePush(t, push, "--refuse-remote", "github.com/", "origin", "https://git.example.invalid/r.git"); code != 1 || strings.Contains(errOut, "REFUSED") {
		t.Fatalf("push to origin: exit=%d stderr=%s, want gate run (1) without REFUSED", code, errOut)
	}
}

func TestPrePushForwardsSkip(t *testing.T) {
	push := "refs/heads/main " + realSHA + " refs/heads/main " + zeroSHA + "\n"
	code, out, errOut := runPrePush(t, push, "--skip=push-gate")
	if code != 0 {
		t.Fatalf("--skip of the only failing check: exit=%d\n%s\n%s", code, out, errOut)
	}
}

func TestPrePushBadArgs(t *testing.T) {
	var o, e bytes.Buffer
	if code := runCLIIn([]string{"pre-push", "a", "b", "c"}, strings.NewReader(""), &o, &e); code != 2 {
		t.Errorf("three positional args: exit=%d, want 2", code)
	}
	if code := runCLIIn([]string{"pre-push", "--nope"}, strings.NewReader(""), &o, &e); code != 2 {
		t.Errorf("unknown flag: exit=%d, want 2", code)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestScanPushedRefsEdges(t *testing.T) {
	if saw, del, err := scanPushedRefs(nil); saw || del || err != nil {
		t.Errorf("nil reader = %v %v %v, want no refs", saw, del, err)
	}
	if _, _, err := scanPushedRefs(errReader{}); err == nil {
		t.Error("read error must surface")
	}
	var o, e bytes.Buffer
	if code := runCLIIn([]string{"pre-push"}, errReader{}, &o, &e); code != 1 {
		t.Errorf("stdin read error: exit=%d, want 1", code)
	}
	// A regular file is not a terminal; /dev/null may or may not be a char
	// device, so only assert the non-file and regular-file cases.
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Error("a regular file is not a terminal")
	}
	if isTerminal(strings.NewReader("")) {
		t.Error("a non-file reader is not a terminal")
	}
	closed, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if isTerminal(closed) {
		t.Error("a closed file (Stat error) is not a terminal")
	}
	if dev, err := os.Open("/dev/null"); err == nil {
		defer dev.Close()
		if !isTerminal(dev) {
			t.Error("/dev/null is a character device")
		}
	}
}

func TestMatchRefusedRemote(t *testing.T) {
	if got := matchRefusedRemote("", "x"); got != "" {
		t.Errorf("empty url matched %q", got)
	}
	if got := matchRefusedRemote("https://h/r", ""); got != "" {
		t.Errorf("empty patterns matched %q", got)
	}
	if got := matchRefusedRemote("https://github.com/r", " , github.com/ "); got != "github.com/" {
		t.Errorf("got %q, want github.com/", got)
	}
}
