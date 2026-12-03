package loop

import (
	"context"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
)

// BuildReport reads what a report needs: every enabled harness's
// observations and rule hits, the candidate ledger, and the rule ledger.
// A zero since reports on every observation.
func BuildReport(ctx context.Context, env *Env, since time.Time) (learn.Report, error) {
	cutoff := ""
	if !since.IsZero() {
		cutoff = since.UTC().Format("2006-01-02")
	}
	st, pending, err := ObserveStore(ctx, env)
	if err != nil {
		return learn.Report{}, err
	}
	ledger, err := ObserveLedger(ctx, env, st, pending)
	if err != nil {
		return learn.Report{}, err
	}
	var window []learn.SessionObservations
	var judged []learn.SessionHits
	for _, h := range env.Harnesses {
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
	if pending != nil {
		if err := pending.RemoteErr(); err != nil {
			env.emit(StoreDown{Err: err})
		}
	}
	candidates, err := learn.LoadCandidates(config.CandidatesPath(env.Home))
	if err != nil {
		return learn.Report{}, err
	}
	r := learn.BuildReport(window, judged, ledger, candidates, cutoff, env.Clock.Now().Format("2006-01-02"))
	r.Home = env.Home
	return r, nil
}
