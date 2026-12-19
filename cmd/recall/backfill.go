package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/state"
)

// initBackfill observes window's sessions, prints the report, and with
// proposeNow then proposes through sync's own upload and propose steps,
// skipping the weekly wait. It reports whether the observe ran.
func initBackfill(ctx context.Context, env *archiveEnv, window string, proposeNow bool) bool {
	if window == "" {
		return false
	}
	runner, err := env.newRunner()
	if err != nil {
		say("backfill: %s\n", scrubOut(errText(err)))
		return false
	}
	cutoff, err := parseSince(window, env.clk.Now())
	var p *loop.ObservePass
	if err == nil {
		p, err = loop.PlanObserve(ctx, env.loop(), loop.ObserveOptions{Runner: runner, Since: cutoff})
	}
	if err != nil {
		say("backfill: %s\n", scrubOut(errText(err)))
		return false
	}
	// One pass at a time: a sync takes the same lock.
	release, ok := state.Lock(loop.LockPath(env.home), workerStale, env.clk.Now())
	if !ok {
		say("backfill: another recall run holds %s; the next sync observes these sessions\n", tilde(loop.LockPath(env.home), env.home))
		return false
	}
	defer release()
	env = env.holding()
	// The lock stays fresh while sessions finish; a backfill that stops
	// making progress lets it go stale.
	lock := loop.LockPath(env.home)
	beat := func() { state.Beat(lock, env.clk.Now()) }
	start := env.clk.Now()
	observe, judge, _ := p.Calls(ctx)
	if observe+judge == 0 {
		say("\nbackfill: no session from %s needs observing\n", windowPhrase(window))
	} else {
		say("\nbackfill: observing %d session(s) from %s\n", observe+judge, windowPhrase(window))
		// Halfway through, a first look at what the observe has found so far.
		halfway := func(done, total int) {
			beat()
			if total < 4 || done != (total+1)/2 {
				return
			}
			if r, err := buildReport(ctx, env, window); err == nil && len(r.Findings) > 0 {
				say("\nbackfill: halfway there.\n")
				_ = wrapped(os.Stdout, func(w io.Writer) { r.WriteFindings(w, 3) })
				say("\n")
			}
		}
		if res, err := p.Execute(ctx, halfway); err != nil || res.Failed > 0 {
			if err != nil {
				fail(err)
			}
			fmt.Fprintf(os.Stderr, "recall: backfill: the observe didn't finish; %s\n", backfillRetry(window, cutoff, env.clk.Now()))
		}
		say("backfill: done in %s\n\n", env.clk.Now().Sub(start).Round(time.Second))
	}
	beat()
	if r, err := buildReport(ctx, env, window); err != nil {
		fmt.Fprintf(os.Stderr, "recall: report: %s\n", scrubOut(errText(err)))
	} else {
		_ = wrapped(os.Stdout, func(w io.Writer) { r.Write(w, 10) })
		say("\n`recall report` shows this again any time.\n")
	}
	if !proposeNow {
		return true
	}
	say("\n")
	beat()
	uctx, cancel := context.WithTimeout(ctx, uploadDeadline)
	defer cancel()
	if n, err := uploadObservations(uctx, env); err != nil {
		fmt.Fprintf(os.Stderr, "recall: upload: %s\n", scrubOut(errText(err)))
	} else if n > 0 {
		say("upload: %d %s to the store\n", n, plural(n, "object", "objects"))
	}
	if res, _ := proposeStepWithin(ctx, env, runner, true, beat); res != resultOK && res != resultFailed && res != resultHeld {
		say("propose: the next sync proposes instead\n")
	}
	return true
}

// backfillRetry says what observes the sessions a backfill from cutoff
// missed: a sync looks back mapWindowDays and no further.
func backfillRetry(window string, cutoff, now time.Time) string {
	if synced, err := parseSince(fmt.Sprintf("%dd", mapWindowDays), now); err == nil && cutoff.Before(synced) {
		return fmt.Sprintf("the next sync retries the last %d days, and `recall observe --since %s` observes the rest", mapWindowDays, window)
	}
	return "the next sync retries what it missed"
}

// storeClaim is the host that proposes for the configured store, or "".
func storeClaim(ctx context.Context, env *archiveEnv) (string, error) {
	st, _, err := openStore(ctx, env)
	if err != nil {
		return "", err
	}
	return loop.ReadClaim(ctx, st)
}
