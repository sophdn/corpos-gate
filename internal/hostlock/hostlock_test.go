package hostlock_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sophdn/corpos-gate/internal/hostlock"
)

// holdFor holds an exclusive flock on path from a separate open file and
// releases it after d.
func holdFor(t *testing.T, path string, d time.Duration) {
	t.Helper()
	holder, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err == nil {
		err = hostlock.LockFile(holder)
	}
	if err != nil {
		t.Fatalf("hold %s: %v", path, err)
	}
	go func() {
		time.Sleep(d)
		_ = hostlock.UnlockFile(holder)
		_ = holder.Close()
	}()
}

// A held lock blocks a second non-blocking flock on the same file, and
// releasing it lets the second succeed.
func TestAcquireWithIsMutuallyExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	lock, skipped, err := hostlock.AcquireWith(path, hostlock.Options{Name: "test lock", Out: io.Discard})
	if err != nil || skipped {
		t.Fatalf("first acquire: skipped=%v err=%v", skipped, err)
	}
	f2, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		lock.Unlock()
		t.Fatalf("open second handle: %v", err)
	}
	defer f2.Close()
	if err := hostlock.TryLockFile(f2); err == nil {
		t.Fatal("second non-blocking flock succeeded while the lock was held")
	}
	lock.Unlock()
	if err := hostlock.TryLockFile(f2); err != nil {
		t.Fatalf("second flock after release: %v", err)
	}
	_ = hostlock.UnlockFile(f2)
}

// With no delay, a contended acquire prints the notice at once, waits for
// the holder, and then holds the lock.
func TestAcquireWithWaitsForHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holdFor(t, path, 150*time.Millisecond)
	var out bytes.Buffer
	lock, skipped, err := hostlock.AcquireWith(path, hostlock.Options{Name: "test lock", Notice: "someone else has it", Out: &out})
	if err != nil || skipped {
		t.Fatalf("acquire: skipped=%v err=%v", skipped, err)
	}
	lock.Unlock()
	if !strings.Contains(out.String(), "someone else has it") {
		t.Errorf("want the waiting notice, got %q", out.String())
	}
}

func TestAcquireWithOpenError(t *testing.T) {
	_, _, err := hostlock.AcquireWith(filepath.Join(t.TempDir(), "nope", "x.lock"), hostlock.Options{Name: "test lock", Out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "open test lock") {
		t.Fatalf("want an open error naming the lock, got %v", err)
	}
}

func TestUnlockIsNilSafe(_ *testing.T) {
	var l *hostlock.Lock
	l.Unlock()
	(&hostlock.Lock{}).Unlock()
}

// A wait shorter than NoticeAfter prints nothing: brief contention stays quiet.
func TestAcquireWithShortWaitPrintsNoNotice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holdFor(t, path, 100*time.Millisecond)
	var out bytes.Buffer
	lock, skipped, err := hostlock.AcquireWith(path, hostlock.Options{
		Name: "test lock", Notice: "still waiting", Out: &out, NoticeAfter: 5 * time.Second,
	})
	if err != nil || skipped {
		t.Fatalf("acquire: skipped=%v err=%v", skipped, err)
	}
	lock.Unlock()
	if out.Len() != 0 {
		t.Errorf("a short wait must print nothing, got %q", out.String())
	}
}

// A wait longer than NoticeAfter prints the notice once the delay passes.
func TestAcquireWithLongWaitPrintsNoticeAfterDelay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holdFor(t, path, 400*time.Millisecond)
	var out bytes.Buffer
	lock, skipped, err := hostlock.AcquireWith(path, hostlock.Options{
		Name: "test lock", Notice: "still waiting", Out: &out, NoticeAfter: 50 * time.Millisecond,
	})
	if err != nil || skipped {
		t.Fatalf("acquire: skipped=%v err=%v", skipped, err)
	}
	lock.Unlock()
	if !strings.Contains(out.String(), "still waiting") {
		t.Errorf("want the notice after the delay, got %q", out.String())
	}
}

// SkipIfHeld returning true makes a contended acquire return at once, skipped,
// with no lock and no notice.
func TestAcquireWithSkipIfHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holdFor(t, path, 10*time.Second)
	var out bytes.Buffer
	asked := false
	lock, skipped, err := hostlock.AcquireWith(path, hostlock.Options{
		Name: "test lock", Notice: "still waiting", Out: &out,
		SkipIfHeld: func() bool { asked = true; return true },
	})
	if err != nil || !skipped || lock != nil {
		t.Fatalf("want skipped with no lock, got lock=%v skipped=%v err=%v", lock, skipped, err)
	}
	if !asked || out.Len() != 0 {
		t.Errorf("asked=%v out=%q", asked, out.String())
	}
}

// SkipIfHeld is not consulted when the lock is free.
func TestAcquireWithSkipIfHeldNotAskedWhenFree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	lock, skipped, err := hostlock.AcquireWith(path, hostlock.Options{
		Name: "test lock", Out: io.Discard,
		SkipIfHeld: func() bool { t.Error("SkipIfHeld asked on a free lock"); return true },
	})
	if err != nil || skipped || lock == nil {
		t.Fatalf("want a held lock, got lock=%v skipped=%v err=%v", lock, skipped, err)
	}
	lock.Unlock()
}
