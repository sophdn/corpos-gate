//go:build unix

package hostlock

import (
	"os"

	"golang.org/x/sys/unix"
)

// LockFile takes an exclusive flock on f, waiting while another holder has it.
func LockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX) }

// TryLockFile takes an exclusive flock on f without waiting. It fails when
// another open file holds the lock.
func TryLockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }

// UnlockFile releases the flock on f.
func UnlockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_UN) }
