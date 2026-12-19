package state

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestDueAndLock(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	stamp := filepath.Join(dir, "state", "archive.stamp")
	if !Due(stamp, time.Hour, now) {
		t.Error("a step that never ran isn't due")
	}
	if err := Touch(stamp, now); err != nil {
		t.Fatal(err)
	}
	if Due(stamp, time.Hour, now.Add(59*time.Minute)) || !Due(stamp, time.Hour, now.Add(time.Hour)) {
		t.Error("due should turn on exactly when the interval has passed")
	}

	lock := filepath.Join(dir, "state", "worker.lock")
	release, ok := Lock(lock, time.Hour, now)
	if !ok {
		t.Fatal("couldn't take a free lock")
	}
	if _, ok := Lock(lock, time.Hour, now.Add(time.Minute)); ok {
		t.Error("took a lock another worker holds")
	}
	release()
	if release, ok = Lock(lock, time.Hour, now); !ok {
		t.Fatal("couldn't take a released lock")
	}
	// A worker that outlives stale is taken over, and when it finally
	// finishes it must not free its successor's lock.
	slow := release
	if _, ok := Lock(lock, time.Hour, now.Add(2*time.Hour)); !ok {
		t.Fatal("a dead worker's lock was never taken over")
	}
	slow()
	if _, ok := Lock(lock, time.Hour, now.Add(2*time.Hour+time.Minute)); ok {
		t.Error("the slow worker's release freed the lock of the worker that took over")
	}
}

// A Lock that made the directory but couldn't write the owner file must
// remove it, or every later worker would see a fresh held lock and refuse
// until the stale window passed.
func TestLockClaimFailureLeavesNoLock(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions are not enforced for root")
	}
	dir := t.TempDir()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	lock := filepath.Join(dir, "worker.lock")
	// A umask masking every permission bit makes Mkdir create the lock
	// directory with no permissions, so the owner-file write inside fails.
	old := syscall.Umask(0o777)
	_, ok := Lock(lock, time.Hour, now)
	syscall.Umask(old)
	if ok {
		t.Fatal("took a lock whose owner file couldn't be written")
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed claim left the lock directory behind (stat err = %v)", err)
	}
	release, ok := Lock(lock, time.Hour, now.Add(time.Minute))
	if !ok {
		t.Fatal("couldn't take the lock after a failed claim")
	}
	release()
}

// Two workers that both see a stale lock race to take it over; exactly one
// may win, or both would run the loop at once.
func TestLockTakeoverIsAtomic(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for i := range 50 {
		lock := filepath.Join(dir, fmt.Sprintf("worker-%d.lock", i))
		if _, ok := Lock(lock, time.Hour, t0); !ok {
			t.Fatal("couldn't take a free lock")
		}
		// Two hours later the lock is stale, and two workers find it at once.
		later := t0.Add(2 * time.Hour)
		var (
			start sync.WaitGroup
			done  sync.WaitGroup
			wins  atomic.Int32
		)
		start.Add(1)
		for range 2 {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				if _, ok := Lock(lock, time.Hour, later); ok {
					wins.Add(1)
				}
			}()
		}
		start.Done()
		done.Wait()
		if got := wins.Load(); got != 1 {
			t.Fatalf("round %d: %d workers took over a stale lock, want exactly 1", i, got)
		}
	}
}

// A lock whose owner process has exited is taken over at once; a live
// owner's is not.
func TestLockTakesOverAnExitedOwner(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	lock := filepath.Join(t.TempDir(), "worker.lock")
	release, ok := Lock(lock, time.Hour, now)
	if !ok {
		t.Fatal("couldn't take a free lock")
	}
	defer release()
	if _, ok := Lock(lock, time.Hour, now.Add(time.Minute)); ok {
		t.Fatal("took a lock this live process holds")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	owner := fmt.Sprintf("%d-%d", cmd.Process.Pid, now.UnixNano())
	if err := os.WriteFile(filepath.Join(lock, "owner"), []byte(owner), 0o644); err != nil {
		t.Fatal(err)
	}
	again, ok := Lock(lock, time.Hour, now.Add(time.Minute))
	if !ok {
		t.Fatal("couldn't take over an exited owner's lock")
	}
	again()
}

// A beat keeps a held lock from reading as stale, and only its holder beats.
func TestBeatKeepsALockFresh(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lock")
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	release, ok := Lock(dir, time.Hour, start)
	if !ok {
		t.Fatal("first lock failed")
	}
	defer release()
	if !Beat(dir, start.Add(50*time.Minute)) {
		t.Fatal("the holder's beat failed")
	}
	if _, ok := Lock(dir, time.Hour, start.Add(90*time.Minute)); ok {
		t.Error("a lock beaten 40 minutes ago was taken over")
	}
	if err := os.WriteFile(filepath.Join(dir, "owner"), []byte("1-0"), 0o644); err != nil {
		t.Fatal(err)
	}
	if Beat(dir, start) {
		t.Error("a beat refreshed a lock another process holds")
	}
}
