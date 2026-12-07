package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
	"github.com/sophdn/corpos-gate/internal/hostlock"
)

// TestMain points the host gate lock at a per-process temp dir, so a
// test-invoked `run --tier=pre-push` uses a throwaway lock instead of the
// real host lock, and these tests never contend with a real gate run
// elsewhere on the machine.
//
// When the binary is re-executed as the nested-run helper (see
// TestNestedRunInsideHolderDoesNotWait), it only acquires the lock and exits.
func TestMain(m *testing.M) {
	if path := os.Getenv(nestedHelperEnv); path != "" {
		os.Exit(runNestedHelper(path))
	}
	d, err := os.MkdirTemp("", "corpos-gate-lock-test-*")
	if err == nil {
		_ = os.Setenv("CORPOS_GATE_LOCK_DIR", d)
	}
	code := m.Run()
	if d != "" {
		_ = os.RemoveAll(d)
	}
	os.Exit(code)
}

// nestedHelperEnv names the lock path the re-executed helper acquires.
const nestedHelperEnv = "CORPOS_GATE_LOCK_TEST_NESTED_HELPER"

// runNestedHelper is the child process: it acquires the gate lock the way a
// nested `corpos-gate run --tier=pre-push` does and exits 0 once it has it.
func runNestedHelper(path string) int {
	release, err := acquireGateLockAt(path, os.Stderr, 0)
	if err != nil {
		return 2
	}
	release()
	return 0
}

// tryLock reports whether a fresh non-blocking flock on path succeeds, i.e.
// nothing holds the lock. It releases the probe lock at once.
func tryLock(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open probe: %v", err)
	}
	defer f.Close()
	if hostlock.TryLockFile(f) != nil {
		return false
	}
	_ = hostlock.UnlockFile(f)
	return true
}

// holdLock holds path from a separate open file and returns its release.
func holdLock(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err == nil {
		err = hostlock.LockFile(f)
	}
	if err != nil {
		t.Fatalf("hold %s: %v", path, err)
	}
	return func() {
		_ = hostlock.UnlockFile(f)
		_ = f.Close()
	}
}

// checkWaitsForHolder holds path from a separate open file, releases it after
// 150ms, and checks that acquireGateLockAt, called meanwhile, blocks until
// then, succeeds, and prints the waiting notice on stderr.
func checkWaitsForHolder(t *testing.T, path string) {
	t.Helper()
	holder := holdLock(t, path)
	go func() {
		time.Sleep(150 * time.Millisecond)
		holder()
	}()
	var errOut bytes.Buffer
	done := make(chan struct{})
	var release func()
	var aerr error
	go func() {
		release, aerr = acquireGateLockAt(path, &errOut, 0)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("acquire did not return within 5s: the wait never completed")
	}
	if aerr != nil {
		t.Fatalf("acquire after wait: %v", aerr)
	}
	release()
	if !strings.Contains(errOut.String(), "another gate run on this machine holds the gate lock") {
		t.Errorf("want the waiting notice, got %q", errOut.String())
	}
}

func TestGateLockForTierPreCommitTakesNoLock(t *testing.T) {
	release, err := gateLockForTier(gate.TierPreCommit, io.Discard)
	if err != nil {
		t.Fatalf("pre-commit should not error: %v", err)
	}
	defer release()
	if !tryLock(t, filepath.Join(gateLockDir(), "run.lock")) {
		t.Error("pre-commit must not take the gate lock")
	}
}

func TestGateLockForTierPrePushAcquiresAndReleases(t *testing.T) {
	path := filepath.Join(gateLockDir(), "run.lock")
	release, err := gateLockForTier(gate.TierPrePush, io.Discard)
	if err != nil {
		t.Fatalf("pre-push acquire: %v", err)
	}
	if tryLock(t, path) {
		t.Fatal("pre-push must take the gate lock")
	}
	release()

	// After release, ci (>= pre-push) can take it again.
	release2, err := gateLockForTier(gate.TierCI, io.Discard)
	if err != nil {
		t.Fatalf("ci acquire after release: %v", err)
	}
	release2()
}

func TestAcquireGateLockAtWaitsForHolder(t *testing.T) {
	checkWaitsForHolder(t, filepath.Join(t.TempDir(), "run.lock"))
}

// A short wait on an unrelated holder prints nothing; the notice is held back
// until the wait passes the delay.
func TestAcquireGateLockAtShortWaitIsQuiet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.lock")
	holder := holdLock(t, path)
	go func() {
		time.Sleep(100 * time.Millisecond)
		holder()
	}()
	var errOut bytes.Buffer
	release, err := acquireGateLockAt(path, &errOut, 5*time.Second)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	release()
	if errOut.Len() != 0 {
		t.Errorf("a short wait must print nothing, got %q", errOut.String())
	}
}

// The holder exports the marker while it holds the lock and restores the
// previous environment when it releases.
func TestAcquireGateLockAtExportsAndRestoresMarker(t *testing.T) {
	t.Setenv(gateLockHeldEnv, "previous")
	path := filepath.Join(t.TempDir(), "run.lock")
	release, err := acquireGateLockAt(path, io.Discard, 0)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	abs, _ := filepath.Abs(path)
	if got := os.Getenv(gateLockHeldEnv); got != abs {
		t.Errorf("while held, %s = %q, want %q", gateLockHeldEnv, got, abs)
	}
	release()
	if got := os.Getenv(gateLockHeldEnv); got != "previous" {
		t.Errorf("after release, %s = %q, want the previous value", gateLockHeldEnv, got)
	}
}

// With no previous marker, release unsets the one the holder exported.
func TestAcquireGateLockAtUnsetsMarkerOnRelease(t *testing.T) {
	t.Setenv(gateLockHeldEnv, "")
	_ = os.Unsetenv(gateLockHeldEnv)
	release, err := acquireGateLockAt(filepath.Join(t.TempDir(), "run.lock"), io.Discard, 0)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	release()
	if _, had := os.LookupEnv(gateLockHeldEnv); had {
		t.Errorf("after release, %s must be unset", gateLockHeldEnv)
	}
}

// A child process started by the lock holder (a custom check that runs
// `corpos-gate run --tier=pre-push`) must not wait on its parent's lock. The
// child inherits the marker the holder exported and runs at once.
func TestNestedRunInsideHolderDoesNotWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.lock")
	release, err := acquireGateLockAt(path, io.Discard, 0)
	if err != nil {
		t.Fatalf("holder acquire: %v", err)
	}
	defer release()

	var childErr bytes.Buffer
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), nestedHelperEnv+"="+path)
	cmd.Stderr = &childErr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("child run failed: %v; stderr: %s", err, childErr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the nested run waited on its parent's lock (deadlock)")
	}
	if !strings.Contains(childErr.String(), "nested") {
		t.Errorf("want the child to say it runs nested, got %q", childErr.String())
	}
	if tryLock(t, path) {
		t.Error("the child must not release or steal the parent's lock")
	}
}

// A marker that names the path while NO process holds the lock (a stale or
// leaked env var) does not skip the lock: the run takes it normally.
func TestStaleMarkerStillTakesLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.lock")
	abs, _ := filepath.Abs(path)
	t.Setenv(gateLockHeldEnv, abs)
	release, err := acquireGateLockAt(path, io.Discard, 0)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()
	if tryLock(t, path) {
		t.Error("a stale marker must not stop the run taking the free lock")
	}
}

// A marker for a DIFFERENT lock path does not skip: an unrelated holder of
// this path is still waited on.
func TestMarkerForOtherPathStillWaits(t *testing.T) {
	t.Setenv(gateLockHeldEnv, filepath.Join(t.TempDir(), "other.lock"))
	checkWaitsForHolder(t, filepath.Join(t.TempDir(), "run.lock"))
}

// With no env override, gateLockDir resolves a real host dir (the production
// path). Tests otherwise set CORPOS_GATE_LOCK_DIR via TestMain, so this is the
// only coverage of the default resolution.
func TestGateLockDirDefaultPath(t *testing.T) {
	t.Setenv("CORPOS_GATE_LOCK_DIR", "")
	if dir := gateLockDir(); dir == "" {
		t.Fatal("gateLockDir returned an empty path with no override")
	}
}

// An unusable cache dir falls back to the system temp dir rather than
// failing the run.
func TestGateLockDirFallsBackToTemp(t *testing.T) {
	t.Setenv("CORPOS_GATE_LOCK_DIR", "")
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", blocker) // a file, so MkdirAll beneath it fails
	if got := gateLockDir(); got != os.TempDir() {
		t.Errorf("gateLockDir = %q, want the temp dir %q", got, os.TempDir())
	}
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	if got := gateLockDir(); got != os.TempDir() {
		t.Errorf("with no cache dir, gateLockDir = %q, want the temp dir %q", got, os.TempDir())
	}
}

func TestAcquireGateLockAtOpenError(t *testing.T) {
	release, err := acquireGateLockAt(filepath.Join(t.TempDir(), "nope", "run.lock"), io.Discard, 0)
	if err == nil {
		t.Fatal("expected an error when the lock dir does not exist")
	}
	release() // safe on error
}

// A heavy-tier run that cannot take the gate lock fails before any check runs
// rather than running unserialized behind a silent error.
func TestRunFailsWhenTheGateLockCannotBeTaken(t *testing.T) {
	t.Setenv("CORPOS_GATE_LOCK_DIR", filepath.Join(t.TempDir(), "missing"))
	cfg := writeGateYML(t, customOnlyConfig)
	var out, errb bytes.Buffer
	if code := runCLI([]string{"run", "--tier=pre-push", "--no-cache", "--config", cfg}, &out, &errb); code != 1 {
		t.Fatalf("exit = %d, want 1\n%s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "could not acquire the gate lock") {
		t.Errorf("want the lock error on stderr, got %q", errb.String())
	}
	if strings.Contains(out.String(), "push-only") {
		t.Errorf("no check may run without the lock:\n%s", out.String())
	}
}
