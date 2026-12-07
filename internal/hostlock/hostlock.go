package hostlock

import (
	"fmt"
	"io"
	"os"
	"time"
)

// Lock is a held exclusive flock. Unlock releases it and is safe on a nil
// receiver or a zero Lock, so a caller that sometimes takes no lock can still
// defer Unlock unconditionally.
type Lock struct{ f *os.File }

// Unlock releases the flock and closes the lock file.
func (l *Lock) Unlock() {
	if l == nil || l.f == nil {
		return
	}
	_ = UnlockFile(l.f)
	_ = l.f.Close()
}

// Options tunes AcquireWith.
type Options struct {
	// Name labels the lock in the open error ("open <name> <path>: ...").
	Name string
	// Notice is printed to Out when another holder has the lock.
	Notice string
	// Out receives Notice.
	Out io.Writer
	// NoticeAfter delays Notice until the wait has lasted this long, so brief
	// contention prints nothing. Zero prints it as soon as the wait begins.
	NoticeAfter time.Duration
	// SkipIfHeld, when set, is asked once another holder is found and before
	// any wait. Returning true makes AcquireWith return (nil, true, nil) at
	// once: the caller runs without the lock (a nested run inside the holder).
	SkipIfHeld func() bool
}

// AcquireWith takes an exclusive flock on path, creating the file if needed.
// It tries a non-blocking lock first; if another holder has it, it asks
// o.SkipIfHeld, and otherwise blocks until the lock is released, printing
// o.Notice once the wait passes o.NoticeAfter. skipped reports that
// SkipIfHeld returned true and no lock is held.
//
// # Errors
//
// Opening the lock file fails when its directory does not exist or is not
// writable: "open <o.Name> <path>: <cause>".
func AcquireWith(path string, o Options) (lock *Lock, skipped bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("open %s %s: %w", o.Name, path, err)
	}
	if TryLockFile(f) == nil {
		return &Lock{f: f}, false, nil
	}
	if o.SkipIfHeld != nil && o.SkipIfHeld() {
		_ = f.Close()
		return nil, true, nil
	}
	waitNoticing(f, o)
	return &Lock{f: f}, false, nil
}

// waitNoticing blocks on the flock and prints o.Notice once the wait passes
// o.NoticeAfter. It returns only after the notice goroutine is done, so Out
// is never written after AcquireWith returns.
func waitNoticing(f *os.File, o Options) {
	if o.NoticeAfter <= 0 {
		fmt.Fprintln(o.Out, o.Notice)
		_ = LockFile(f)
		return
	}
	got := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTimer(o.NoticeAfter)
		defer t.Stop()
		select {
		case <-t.C:
			fmt.Fprintln(o.Out, o.Notice)
		case <-got:
		}
	}()
	_ = LockFile(f)
	close(got)
	<-finished
}
