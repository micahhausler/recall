package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/model"
)

// deadlineProbe is a runner that notes how long its calls may still run.
type deadlineProbe struct {
	inner model.Runner
	calls int
	left  time.Duration
}

func (r *deadlineProbe) Run(ctx context.Context, c model.Call, in string) (string, model.Usage, error) {
	r.calls++
	if dl, ok := ctx.Deadline(); ok {
		r.left = time.Until(dl)
	}
	return r.inner.Run(ctx, c, in)
}

// A backfill holds the lock a sync takes and stops short of its stale age.
func TestBackfillStopsBeforeLockIsStale(t *testing.T) {
	f := newHookFixture(t)
	f.transcript(t, "s-0001", f.clk.T.Add(-48*time.Hour))
	probe := &deadlineProbe{inner: f.runner}
	f.env.runner = probe
	captureStderr(t, func() {
		captureStdout(t, func() { initBackfill(context.Background(), f.env, "30d", false) })
	})
	if probe.calls == 0 {
		t.Fatal("the backfill observed nothing")
	}
	if margin := workerStale - 10*time.Minute; probe.left <= 0 || probe.left > margin {
		t.Errorf("the backfill's observe had %s left to run (0 is no deadline); want at most %s, ten minutes short of the lock's stale age", probe.left, margin)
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
