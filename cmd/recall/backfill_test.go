package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/state"
)

// lockProbe is a runner whose every call takes 90 minutes on the fake
// clock, and which notes whether another run could take the lock then.
type lockProbe struct {
	inner    model.Runner
	clk      *clock.Fake
	lock     string
	calls    int
	deadline bool
	taken    bool
}

func (r *lockProbe) Run(ctx context.Context, c model.Call, in string) (string, model.Usage, error) {
	r.calls++
	if _, ok := ctx.Deadline(); ok {
		r.deadline = true
	}
	if release, ok := state.Lock(r.lock, workerStale, r.clk.T); ok {
		r.taken = true
		release()
	}
	r.clk.T = r.clk.T.Add(90 * time.Minute)
	return r.inner.Run(ctx, c, in)
}

// A backfill keeps the lock fresh while its sessions finish, with no
// deadline that cuts it at the lock's stale age.
func TestBackfillKeepsTheLockWhileItProgresses(t *testing.T) {
	f := newHookFixture(t)
	f.env.settings.Learn.ObserveWorkers = 1
	for i := range 3 {
		f.transcript(t, fmt.Sprintf("s-%04d", i), f.clk.T.Add(-time.Duration(48+i)*time.Hour))
	}
	probe := &lockProbe{inner: f.runner, clk: f.clk, lock: loop.LockPath(f.home)}
	f.env.runner = probe
	captureStderr(t, func() {
		captureStdout(t, func() { initBackfill(context.Background(), f.env, "30d", false) })
	})
	if probe.calls != 3 {
		t.Fatalf("the backfill observed %d session(s), want 3", probe.calls)
	}
	if probe.taken {
		t.Error("another run took the lock while the backfill made progress")
	}
	if probe.deadline {
		t.Error("the backfill's observe ran under a deadline")
	}
}

// A backfill that reaches past a sync's window names the command that
// observes the rest of what it missed.
func TestBackfillSaysWhatObservesTheRest(t *testing.T) {
	for window, want := range map[string]string{
		"30d": "the next sync retries what it missed",
		"90d": "`recall observe --since 90d` observes the rest",
		"all": "`recall observe --since all` observes the rest",
	} {
		f := newHookFixture(t)
		f.transcript(t, "s-0001", f.clk.T.Add(-48*time.Hour))
		f.env.runner = &failingRunner{scriptedRunner: f.runner, all: true}
		var stderr string
		captureStdout(t, func() {
			stderr = captureStderr(t, func() { initBackfill(context.Background(), f.env, window, false) })
		})
		if !strings.Contains(stderr, want) {
			t.Errorf("%s: stderr = %q, want %q", window, stderr, want)
		}
	}
}
