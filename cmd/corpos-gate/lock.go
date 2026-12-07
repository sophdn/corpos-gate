package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
	"github.com/sophdn/corpos-gate/internal/hostlock"
)

// gateLockHeldEnv is the marker a gate run exports while it holds the host
// lock. Its value is the absolute lock path. Custom checks inherit it, so a
// nested `corpos-gate run --tier=pre-push` started by the holder knows the
// lock it finds held is its own ancestor's and runs at once instead of
// waiting on it forever.
const gateLockHeldEnv = "CORPOS_GATE_LOCK_HELD"

// gateLockNoticeAfter is how long a run waits on an unrelated holder before it
// says so on stderr. Brief contention stays quiet.
const gateLockNoticeAfter = 2 * time.Second

// gateLockDir resolves the directory holding the host-wide gate lock. The
// CORPOS_GATE_LOCK_DIR override points it elsewhere (the gate's own tests use
// a temp dir, so they never contend with a real gate run on the machine).
// Default: <user cache dir>/corpos-gate, falling back to the system temp dir
// when the cache dir cannot be resolved or created.
func gateLockDir() string {
	if d := os.Getenv("CORPOS_GATE_LOCK_DIR"); d != "" {
		return d
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return os.TempDir()
	}
	dir := filepath.Join(base, "corpos-gate")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return os.TempDir()
	}
	return dir
}

// gateLockForTier takes the host-wide gate lock for the tiers that run the
// heavy test suite (pre-push and ci), so two such runs on one machine
// serialize instead of doubling the CPU and disk load. Under that load, tests
// with timeouts can fail on a tree that passes alone. It takes no lock for
// the fast pre-commit tier, so a quick commit is never blocked behind a long
// run. The lock lives at a HOST path (not a repo path) because the contention
// is host-wide: two different repos' heavy runs collide just the same. flock
// auto-releases on process death, so a crashed gate never wedges the next,
// and it costs nothing on a CI runner that runs one job at a time.
//
// The returned release is always non-nil and safe to defer.
func gateLockForTier(tier gate.Tier, stderr io.Writer) (release func(), err error) {
	if tier < gate.TierPrePush {
		return func() {}, nil
	}
	return acquireGateLockAt(filepath.Join(gateLockDir(), "run.lock"), stderr, gateLockNoticeAfter)
}

// acquireGateLockAt takes the exclusive gate flock on path. It is re-entrant
// for a descendant of the holder: when the lock is held and gateLockHeldEnv
// names this path, the run is nested inside the holder and proceeds without
// the lock. Otherwise it waits, saying so on stderr once the wait passes
// noticeAfter. While held, the marker is exported so child processes inherit
// it; release restores the previous environment.
//
// A leaked marker in an unrelated process is safe: it matters only while the
// lock is actually held, and its worst effect is one unserialized run (the
// pre-lock behavior), never a deadlock.
func acquireGateLockAt(path string, stderr io.Writer, noticeAfter time.Duration) (release func(), err error) {
	abs, aerr := filepath.Abs(path)
	if aerr != nil {
		abs = path
	}
	lock, nested, err := hostlock.AcquireWith(path, hostlock.Options{
		Name:        "gate lock",
		Notice:      "corpos-gate: another gate run on this machine holds the gate lock (" + abs + ") — waiting for it to finish…",
		Out:         stderr,
		NoticeAfter: noticeAfter,
		SkipIfHeld:  func() bool { return os.Getenv(gateLockHeldEnv) == abs },
	})
	if err != nil {
		return func() {}, err
	}
	if nested {
		fmt.Fprintln(stderr, "corpos-gate: nested run inside the gate run that holds the gate lock — running without waiting")
		return func() {}, nil
	}
	prev, had := os.LookupEnv(gateLockHeldEnv)
	_ = os.Setenv(gateLockHeldEnv, abs)
	return func() {
		if had {
			_ = os.Setenv(gateLockHeldEnv, prev)
		} else {
			_ = os.Unsetenv(gateLockHeldEnv)
		}
		lock.Unlock()
	}, nil
}
