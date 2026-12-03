package main

import (
	"context"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
)

// buildReport reads what a report needs: every enabled harness's
// observations and rule hits, the candidate ledger, and the rule ledger.
func buildReport(ctx context.Context, env *archiveEnv, since string) (learn.Report, error) {
	cutoffTime, err := parseSince(since, env.clk.Now())
	if err != nil {
		return learn.Report{}, err
	}
	cutoff := ""
	if !cutoffTime.IsZero() {
		cutoff = cutoffTime.UTC().Format("2006-01-02")
	}
	st, pending, err := loop.ObserveStore(ctx, env.loop())
	if err != nil {
		return learn.Report{}, err
	}
	ledger, err := loop.ObserveLedger(ctx, env.loop(), st, pending)
	if err != nil {
		return learn.Report{}, err
	}
	var window []learn.SessionObservations
	var judged []learn.SessionHits
	for _, h := range env.harnesses {
		w, err := learn.ListObservations(ctx, st, h.Name())
		if err != nil {
			return learn.Report{}, err
		}
		window = append(window, w...)
		j, err := learn.ListHits(ctx, st, h.Name())
		if err != nil {
			return learn.Report{}, err
		}
		judged = append(judged, j...)
	}
	warnRemote(pending)
	candidates, err := learn.LoadCandidates(config.CandidatesPath(env.home))
	if err != nil {
		return learn.Report{}, err
	}
	r := learn.BuildReport(window, judged, ledger, candidates, cutoff, env.clk.Now().Format("2006-01-02"))
	r.Home = env.home
	return r, nil
}
