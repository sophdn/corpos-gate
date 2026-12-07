//go:build windows

package hostlock

import (
	"os"

	"golang.org/x/sys/windows"
)

// Windows has no flock. LockFileEx locks a byte range per file handle, which
// gives the same exclusion between two opens of one file, and the lock goes
// when the handle closes or the process dies. The lock is mandatory for the
// range it covers, so it sits on one byte far past any real content: reads and
// writes of the lock file by other handles still work.
const (
	lockOffsetLow  = 0xFFFFFFFF
	lockOffsetHigh = 0x7FFFFFFF
)

func lockRange(f *os.File, flags uint32) error {
	ol := windows.Overlapped{Offset: lockOffsetLow, OffsetHigh: lockOffsetHigh}
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol)
}

// LockFile takes an exclusive lock on f, waiting while another holder has it.
func LockFile(f *os.File) error { return lockRange(f, windows.LOCKFILE_EXCLUSIVE_LOCK) }

// TryLockFile takes an exclusive lock on f without waiting. It fails when
// another open file holds the lock.
func TryLockFile(f *os.File) error {
	return lockRange(f, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY)
}

// UnlockFile releases the lock on f.
func UnlockFile(f *os.File) error {
	ol := windows.Overlapped{Offset: lockOffsetLow, OffsetHigh: lockOffsetHigh}
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}
