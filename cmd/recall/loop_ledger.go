package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/store"
)

// LedgerTargets are the files whose bullets are rules: the global targets
// and every existing context file of the listed repos.
func LedgerTargets(env *loop.Env, repos []learn.Repo) []string {
	targets := append([]string{}, env.Settings.Learn.Targets...)
	for _, repo := range repos {
		targets = append(targets, repo.Paths()...)
	}
	return targets
}

// publishLedger writes the ledger to the store as its newest version,
// after a reduce or apply. Only the reducer writes one; a store nobody has
// claimed is claimed first, since the host running the reduce is its
// reducer. On any other host (a forced run), the reviews this run recorded
// go to a per-host store object instead, which the reducer folds into the
// shared ledger at its next sync. Failing to claim or publish fails the
// run, after the caller has saved and reported what it made: the local
// ledger holds the result, and a run that exits clean while the store never
// changes hides a missing grant for weeks.
func publishLedger(ctx context.Context, env *loop.Env, st store.Store, ledger *learn.Ledger) error {
	fail := func(err error) error {
		return fmt.Errorf("publishing the rule ledger to the store: %w%s", err, grantHint(err))
	}
	host := env.Settings.Host
	claim, err := loop.ReadClaim(ctx, st)
	if err != nil {
		return fail(err)
	}
	if claim == "" {
		if err := loop.TakeClaim(ctx, st, host); err != nil {
			return fail(err)
		}
		if claim, err = loop.ReadClaim(ctx, st); err != nil {
			return fail(err)
		}
	}
	if claim != host {
		key, perr := learn.PutHostReviews(ctx, st, host, ledger, env.Clock.Now())
		env.Emit(loop.NotProposer{Claim: claim, Host: host, ReviewsKey: key, ReviewsErr: perr})
		return nil
	}
	if _, err := learn.PutStoreLedger(ctx, st, ledger, env.Clock.Now()); err != nil {
		return fail(err)
	}
	return nil
}

// checkProposerWrites fails a reduce before its model call when this host
// can't write what the reduce ends by writing: the reducer claim on an
// unclaimed store, which it takes now rather than after, and a new ledger
// version. A host that isn't the reducer writes neither.
func checkProposerWrites(ctx context.Context, env *loop.Env, st store.Store) error {
	fail := func(err error) error {
		return fmt.Errorf("this host reduces for the store but can't write to it: %w%s", err, grantHint(err))
	}
	claim, err := loop.ReadClaim(ctx, st)
	if err != nil {
		return nil // proposerGate already warned; the publish reports it
	}
	if claim == "" {
		if err := loop.TakeClaim(ctx, st, env.Settings.Host); err != nil {
			return fail(err)
		}
		claim = env.Settings.Host
	}
	if claim != env.Settings.Host {
		return nil
	}
	if err := learn.CheckStoreLedgerWrite(ctx, st); err != nil {
		return fail(err)
	}
	return nil
}

// grantHint points a denied store write at the grants it needs.
func grantHint(err error) string {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "accessdenied") || strings.Contains(msg, "statuscode: 403") || strings.Contains(msg, "permission denied") {
		return "; the reducer needs s3:PutObject on learn/reducer, learn/proposer, and ledger/* (docs/store.md lists every grant)"
	}
	return ""
}

// proposerGate refuses a reduce on a machine that isn't the store's reducer,
// unless forced: a reduce here would assign rule ids the store ledger never
// learns. An unclaimed store passes, and the reduce claims it; a store that
// can't be read warns and passes, so an offline sync never wedges.
func proposerGate(ctx context.Context, env *loop.Env, st store.Store, force bool) error {
	claim, err := loop.ReadClaim(ctx, st)
	if err != nil {
		env.Emit(loop.ClaimUnreadable{Err: err})
		return nil
	}
	if claim == "" || claim == env.Settings.Host || force {
		return nil
	}
	return fmt.Errorf("%s is this store's proposing machine and this machine is %s, so proposing here would assign rule ids the store ledger never learns; "+
		"propose there, run `recall init --claim` here if %s is gone, or pass --force to propose anyway (the store ledger stays unwritten)",
		claim, env.Settings.Host, claim)
}

// LedgerAndHits loads the synced ledger with every harness's rule hits
// applied, and returns the observations it read alongside it.
func LedgerAndHits(ctx context.Context, env *loop.Env, st store.Store, strict bool) (*learn.Ledger, []learn.SessionObservations, error) {
	ledger, err := loop.SyncedLedger(ctx, env, st, strict)
	if err != nil {
		return nil, nil, err
	}
	undated := 0
	// One ApplyHits call over every harness's hits: it recomputes each
	// rule's dates from all hits for the rule, so a partial batch would
	// drop the other harnesses' dates.
	var window []learn.SessionObservations
	var judged []learn.SessionHits
	for _, h := range env.Harnesses {
		w, err := learn.ListObservations(ctx, st, h.Name())
		if err != nil {
			return nil, nil, err
		}
		window = append(window, w...)
		j, err := learn.ListHits(ctx, st, h.Name())
		if err != nil {
			return nil, nil, err
		}
		judged = append(judged, j...)
	}
	ledger.ApplyHits(window, judged)
	for _, so := range window {
		if !so.Dated() {
			undated++
		}
	}
	if undated > 0 {
		env.Emit(loop.ObservedUndated{N: undated})
	}
	return ledger, window, nil
}

// refreshReviews updates the ledger's pending reviews from their
// publishers. A publisher that can't answer is a warning, not a stop: its
// reviews stay pending and hold their proposals back.
func refreshReviews(ctx context.Context, env *loop.Env, ledger *learn.Ledger) {
	n, err := ledger.RefreshReviews(ctx, env.Publisher, env.Clock.Now())
	if err != nil {
		env.Emit(loop.ReviewCheckFailed{Err: err})
	}
	if n > 0 {
		env.Emit(loop.ReviewsDecided{N: n})
	}
}

// Reviews refreshes the ledger's reviews from their publishers, saves the
// ledger, and returns its reviews.
func Reviews(ctx context.Context, env *loop.Env) ([]learn.Review, error) {
	st, err := env.OpenStore(ctx)
	if err != nil {
		return nil, err
	}
	ledger, err := loop.SyncedLedger(ctx, env, st, false)
	if err != nil {
		return nil, err
	}
	refreshReviews(ctx, env, ledger)
	if err := ledger.Save(config.LedgerPath(env.Home)); err != nil {
		return nil, err
	}
	return ledger.Reviews, nil
}

// RulesSync puts new or hand-edited rules from the targets on the ledger
// and saves it.
func RulesSync(ctx context.Context, env *loop.Env) error {
	st, err := env.OpenStore(ctx)
	if err != nil {
		return err
	}
	ledger, err := loop.SyncedLedger(ctx, env, st, false)
	if err != nil {
		return err
	}
	repos, err := loop.Repos(ctx, env)
	if err != nil {
		return err
	}
	res, err := ledger.SyncTargets(LedgerTargets(env, repos), env.Clock.Now())
	if err != nil {
		return err
	}
	path := config.LedgerPath(env.Home)
	if err := ledger.Save(path); err != nil {
		return err
	}
	env.Emit(loop.RulesSynced{Path: path, Rules: len(ledger.Rules), Added: res.Added, Removed: res.Removed, Reworded: res.Reworded, Moved: res.Moved})
	return nil
}
