package loop

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/state"
)

// A held lock refuses a rules sync, and a caller that holds it runs one.
func TestRulesSyncHonorsTheLock(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	release, ok := state.Lock(LockPath(f.env.Home), LockStale, f.env.Clock.Now())
	if !ok {
		t.Fatal("couldn't take the lock")
	}
	defer release()
	err := RulesSync(ctx, f.env)
	var held *LockedError
	if !errors.Is(err, ErrLocked) || !errors.As(err, &held) || held.Lock != LockPath(f.env.Home) {
		t.Fatalf("err = %v, want ErrLocked naming the lock", err)
	}
	if _, err := os.Stat(config.LedgerPath(f.env.Home)); !os.IsNotExist(err) {
		t.Errorf("ledger written while locked: %v", err)
	}
	if err := RulesSync(ctx, f.env.locked()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config.LedgerPath(f.env.Home)); err != nil {
		t.Errorf("no ledger after a locked caller's sync: %v", err)
	}
}

// A read that failed is read again; one that succeeded is not.
func TestMemoRetriesErrors(t *testing.T) {
	var m memo[int]
	n := 0
	read := func() (int, error) {
		n++
		if n == 1 {
			return 0, errors.New("transient")
		}
		return n, nil
	}
	if _, err := m.get(read); err == nil {
		t.Fatal("want the first read's error")
	}
	if v, err := m.get(read); err != nil || v != 2 {
		t.Fatalf("second read = %d, %v", v, err)
	}
	if v, _ := m.get(read); v != 2 || n != 2 {
		t.Errorf("third read = %d after %d reads, want the kept 2", v, n)
	}
}
