package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/micahhausler/recall/internal/hook"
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
		fmt.Printf("backfill: %s\n", scrubOut(errText(err)))
		return false
	}
	p, err := planMap(ctx, env, runner, window, 0, false, 0)
	if err != nil {
		fmt.Printf("backfill: %s\n", scrubOut(errText(err)))
		return false
	}
	// One pass at a time: a session ending now starts the hook worker, and
	// a sync takes the same lock.
	dir := hookStateDir(env)
	release, ok := hook.Lock(filepath.Join(dir, "hook.lock"), workerStale, env.clk.Now())
	if !ok {
		fmt.Println("backfill: a sync or the session hook's worker is running; it observes these sessions instead")
		return false
	}
	defer release()
	start := env.clk.Now()
	observe, judge, _ := p.calls(ctx)
	if observe+judge == 0 {
		fmt.Printf("\nbackfill: no session from %s needs observing\n", windowPhrase(window))
	} else {
		fmt.Printf("\nbackfill: observing %d session(s) from %s\n", observe+judge, windowPhrase(window))
		// Halfway through, a first look at what the observe has found so far.
		halfway := func(done, total int) {
			if total < 4 || done != (total+1)/2 {
				return
			}
			if r, err := buildReport(ctx, env, window); err == nil && len(r.Findings) > 0 {
				fmt.Printf("\nbackfill: halfway there.\n")
				r.WriteFindings(os.Stdout, 3)
				fmt.Println()
			}
		}
		if code := p.execute(ctx, nil, halfway); code != 0 {
			fmt.Fprintln(os.Stderr, "recall: backfill: the observe didn't finish; the next sync retries what it missed")
		}
		fmt.Printf("backfill: done in %s\n\n", env.clk.Now().Sub(start).Round(time.Second))
	}
	if r, err := buildReport(ctx, env, window); err != nil {
		fmt.Fprintf(os.Stderr, "recall: report: %s\n", scrubOut(errText(err)))
	} else {
		r.Write(os.Stdout, 10)
		fmt.Println("\nrecall report shows this again any time.")
	}
	if !proposeNow {
		return true
	}
	fmt.Println()
	if n, err := uploadObservations(ctx, env); err != nil {
		fmt.Fprintf(os.Stderr, "recall: upload: %s\n", scrubOut(errText(err)))
	} else if n > 0 {
		fmt.Printf("upload: %d %s to the store\n", n, plural(n, "object", "objects"))
	}
	if res, _ := proposeStep(ctx, env, runner, true); res != resultOK && res != resultFailed {
		fmt.Println("propose: the next sync proposes instead")
	}
	return true
}

// storeClaim is the host that proposes for the configured store, or "".
func storeClaim(ctx context.Context, env *archiveEnv) (string, error) {
	st, _, err := openStore(ctx, env)
	if err != nil {
		return "", err
	}
	return storeReducer(ctx, st)
}
