// Package state holds the lock and stamps a sync, an init backfill, and
// an import share in recall's state directory.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Lock takes a lock directory so one run of a sync, backfill, or import
// holds it at a time. ok is false when another holds it. A lock older than
// stale was left by a run that died, and is taken over. release gives the
// lock up only if this run still holds it: a run that outlived stale and
// was taken over must not free the lock of the run that replaced it. A
// lock whose owner process is gone is taken over at once.
func Lock(dir string, stale time.Duration, now time.Time) (release func(), ok bool) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, false
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		if !dead(dir, stale, now) {
			return nil, false
		}
		// A dead worker's lock. Takeovers go one at a time through a guard
		// directory, and the holder checks the lock is still stale before
		// replacing it: a worker that saw it stale before another finished
		// its takeover would otherwise replace the new owner's lock, and
		// both would run.
		guard := dir + ".takeover"
		if err := os.Mkdir(guard, 0o755); err != nil {
			// Another worker is taking over. A guard older than stale was
			// left by one that died mid-takeover; clear it for a later call.
			if older(guard, stale, now) {
				_ = os.RemoveAll(guard)
			}
			return nil, false
		}
		defer os.Remove(guard)
		_ = os.Chtimes(guard, now, now)
		if !dead(dir, stale, now) {
			return nil, false
		}
		if err := os.RemoveAll(dir); err != nil {
			return nil, false
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			return nil, false
		}
	}
	token := fmt.Sprintf("%d-%d", os.Getpid(), now.UnixNano())
	owner := filepath.Join(dir, "owner")
	if err := os.WriteFile(owner, []byte(token), 0o644); err != nil {
		// Remove the directory this worker just made, or it would sit
		// there as an ownerless held lock until the stale window passed.
		_ = os.RemoveAll(dir)
		return nil, false
	}
	// The lock's age is counted from the injected clock.
	if err := os.Chtimes(dir, now, now); err != nil {
		_ = os.RemoveAll(dir)
		return nil, false
	}
	return func() {
		if held, err := os.ReadFile(owner); err == nil && string(held) == token {
			os.Remove(owner)
			os.Remove(dir)
		}
	}, true
}

// Beat marks a lock this process holds as fresh at now, so a run that
// keeps making progress outlives the stale age; it reports false when
// this process doesn't hold dir.
func Beat(dir string, now time.Time) bool {
	data, err := os.ReadFile(filepath.Join(dir, "owner"))
	if err != nil || strings.SplitN(string(data), "-", 2)[0] != strconv.Itoa(os.Getpid()) {
		return false
	}
	return os.Chtimes(dir, now, now) == nil
}

// dead says a held lock is older than stale or its owner process has exited.
func dead(dir string, stale time.Duration, now time.Time) bool {
	return older(dir, stale, now) || ownerGone(dir)
}

// ownerGone says the lock's owner file names a process that has exited.
func ownerGone(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "owner"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.SplitN(string(data), "-", 2)[0])
	if err != nil || pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	err = p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

// older says whether path exists and was last modified at least age before
// now.
func older(path string, age time.Duration, now time.Time) bool {
	st, err := os.Stat(path)
	return err == nil && now.Sub(st.ModTime()) >= age
}
