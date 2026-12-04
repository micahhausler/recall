package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/state"
)

// ErrLocked is a step refused because a sync or backfill holds the state lock.
var ErrLocked = errors.New("the state lock is held")

// LockStale is how old a held state lock is before it counts as dead.
const LockStale = 2 * time.Hour

// LockPath is the state lock a sync, a backfill, and every ledger writer take.
func LockPath(home string) string {
	return filepath.Join(config.StateDir(home), "hook.lock")
}

// LockedError is ErrLocked naming the lock.
type LockedError struct{ Lock string }

func (e *LockedError) Error() string { return fmt.Sprintf("%v: %s", ErrLocked, e.Lock) }
func (e *LockedError) Unwrap() error { return ErrLocked }

// lock takes the state lock unless the caller holds it, and bounds ctx
// short of the lock's stale age when it took it.
func (e *Env) lock(ctx context.Context) (context.Context, func(), error) {
	if e.Locked {
		return ctx, func() {}, nil
	}
	path := LockPath(e.Home)
	release, ok := state.Lock(path, LockStale, e.Clock.Now())
	if !ok {
		if _, err := os.Stat(path); err != nil {
			return ctx, nil, fmt.Errorf("taking the state lock %s: %w", path, err)
		}
		return ctx, nil, &LockedError{Lock: path}
	}
	ctx, cancel := context.WithTimeout(ctx, LockStale-10*time.Minute)
	return ctx, func() { cancel(); release() }, nil
}

// locked is a copy of e that says its caller holds the lock.
func (e *Env) locked() *Env {
	c := *e
	c.Locked = true
	return &c
}
