package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/store"
)

// ledgerTargets are the files whose bullets are rules: the global targets
// and every existing context file of the listed repos.
func ledgerTargets(env *archiveEnv, repos []learn.Repo) []string {
	targets := append([]string{}, env.settings.Learn.Targets...)
	for _, repo := range repos {
		targets = append(targets, repo.Paths()...)
	}
	return targets
}

// publishStoreLedger writes the ledger to the store as its newest version,
// after a reduce or apply. Only the reducer writes one; a store nobody has
// claimed is claimed first, since the host running the reduce is its
// reducer. On any other host (a forced run), the reviews this run recorded
// go to a per-host store object instead, which the reducer folds into the
// shared ledger at its next sync. Failing to claim or publish fails the
// run, after the caller has saved and printed what it made: the local
// ledger holds the result, and a run that exits clean while the store never
// changes hides a missing grant for weeks.
func publishStoreLedger(ctx context.Context, env *archiveEnv, st store.Store, ledger *learn.Ledger) error {
	fail := func(err error) error {
		return fmt.Errorf("publishing the rule ledger to the store: %w%s", err, grantHint(err))
	}
	host := env.settings.Host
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
		note := "it recorded no proposal the store ledger lacks"
		if key, perr := learn.PutHostReviews(ctx, st, host, ledger, env.clk.Now()); perr != nil {
			note = fmt.Sprintf("writing this run's proposals for the proposing machine failed (%v); they stay on this host's local ledger until a later run writes them", perr)
		} else if key != "" {
			note = fmt.Sprintf("proposals recorded by this run were written to %s, and the proposing machine folds them into the shared ledger at its next sync", key)
		}
		fmt.Fprintf(os.Stderr, "recall: note: %s is this store's proposing machine and this machine is %s, so this host didn't write the store ledger; %s; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", claim, host, note, claim)
		return nil
	}
	if _, err := learn.PutStoreLedger(ctx, st, ledger, env.clk.Now()); err != nil {
		return fail(err)
	}
	return nil
}

// checkReducerWrites fails a reduce before its model call when this host
// can't write what the reduce ends by writing: the reducer claim on an
// unclaimed store, which it takes now rather than after, and a new ledger
// version. A host that isn't the reducer writes neither.
func checkReducerWrites(ctx context.Context, env *archiveEnv, st store.Store) error {
	fail := func(err error) error {
		return fmt.Errorf("this host reduces for the store but can't write to it: %w%s", err, grantHint(err))
	}
	claim, err := loop.ReadClaim(ctx, st)
	if err != nil {
		return nil // reducerGate already warned; the publish reports it
	}
	if claim == "" {
		if err := loop.TakeClaim(ctx, st, env.settings.Host); err != nil {
			return fail(err)
		}
		claim = env.settings.Host
	}
	if claim != env.settings.Host {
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

// reducerGate refuses a reduce on a machine that isn't the store's reducer,
// unless forced: a reduce here would assign rule ids the store ledger never
// learns. An unclaimed store passes, and the reduce claims it; a store that
// can't be read warns and passes, so an offline sync never wedges.
func reducerGate(ctx context.Context, env *archiveEnv, st store.Store, force bool) error {
	claim, err := loop.ReadClaim(ctx, st)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: warning: couldn't read which machine proposes for this store (%v); proposing anyway\n", err)
		return nil
	}
	if claim == "" || claim == env.settings.Host || force {
		return nil
	}
	return fmt.Errorf("%s is this store's proposing machine and this machine is %s, so proposing here would assign rule ids the store ledger never learns; "+
		"propose there, run `recall init --claim` here if %s is gone, or pass --force to propose anyway (the store ledger stays unwritten)",
		claim, env.settings.Host, claim)
}

// loadLedgerAndHits loads the synced ledger with every harness's rule hits
// applied, and returns the observations it read alongside it.
func loadLedgerAndHits(ctx context.Context, env *archiveEnv, st store.Store, strict bool) (*learn.Ledger, []learn.SessionObservations, error) {
	ledger, err := loop.SyncedLedger(ctx, env.loop(), st, strict)
	if err != nil {
		return nil, nil, err
	}
	undated := 0
	// One ApplyHits call over every harness's hits: it recomputes each
	// rule's dates from all hits for the rule, so a partial batch would
	// drop the other harnesses' dates.
	var window []learn.SessionObservations
	var judged []learn.SessionHits
	for _, h := range env.harnesses {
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
		fmt.Fprintf(os.Stderr, "recall: warning: %d session(s) were mapped before observations carried the session's own time, "+
			"so their evidence is dated by the day they were observed; `recall observe --since all` reads them again\n", undated)
	}
	return ledger, window, nil
}

// refreshReviews updates the ledger's pending reviews from their
// publishers. A publisher that can't answer is a warning, not a stop: its
// reviews stay pending and hold their proposals back.
func refreshReviews(ctx context.Context, env *archiveEnv, ledger *learn.Ledger) {
	n, err := ledger.RefreshReviews(ctx, env.publisher, env.clk.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: warning: checking proposals: %v\n", err)
	}
	if n > 0 {
		fmt.Printf("proposals: %d decided since the last check\n", n)
	}
}

func learnRulesSync(ctx context.Context, env *archiveEnv) int {
	st, _, err := openStore(ctx, env)
	if err != nil {
		return fail(err)
	}
	ledger, err := loop.SyncedLedger(ctx, env.loop(), st, false)
	if err != nil {
		return fail(err)
	}
	repos, err := loop.Repos(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	res, err := ledger.SyncTargets(ledgerTargets(env, repos), env.clk.Now())
	if err != nil {
		return fail(err)
	}
	if err := ledger.Save(config.LedgerPath(env.home)); err != nil {
		return fail(err)
	}
	fmt.Printf("ledger %s: %d rule(s), %d added, %d removed, %d reworded, %d moved\n",
		tilde(config.LedgerPath(env.home), env.home), len(ledger.Rules), res.Added, res.Removed, res.Reworded, res.Moved)
	return 0
}
