// Package hostlock takes an exclusive advisory flock on a lock file, printing
// a one-line notice and then blocking when another process already holds it.
//
// ## Intended use
//
// **Workflow served:** serializing a heavy run across processes on one
// machine: corpos-gate's pre-push and ci runs, whose full test suites would
// otherwise compete for the same CPU and disk.
//
// **Invocation pattern:** lock, skipped, err := hostlock.AcquireWith(path,
// opts); handle err; defer lock.Unlock(). Options carries a delayed notice
// (NoticeAfter) and a SkipIfHeld hook, which corpos-gate uses to let a nested
// run inside the holder proceed without waiting.
//
// **Success shape:** a held *Lock. flock is per-open-file-description, so it
// auto-releases when the holding process dies and needs no stale-file cleanup.
// On Windows the same exclusion comes from LockFileEx (lockfile_windows.go).
// LockFile, TryLockFile and UnlockFile are the per-OS primitives.
//
// **Non-goals:** no timeout and no lock-file removal; a blocking flock does
// not fail in practice, so its rare error is ignored (the run then proceeds
// un-serialized, the pre-lock behavior).
package hostlock
