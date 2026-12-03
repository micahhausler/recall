package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/extension"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/lint"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// applyRun applies one reduce run. done reports whether the run is settled:
// it applied, or there was genuinely nothing to apply; a run an earlier
// apply already finished is not this run's success, so a caller pacing
// itself by the result never counts a dropped run as done.
func applyRun(ctx context.Context, env *archiveEnv, dir string, dryRun bool) (code int, done bool) {
	st, _, err := openStore(ctx, env)
	if err != nil {
		return fail(err), false
	}
	// Strict: an apply publishes proposals the pending reviews don't
	// already cover, so a review missed here re-publishes one (SyncedLedger).
	ledger, err := loop.SyncedLedger(ctx, env.loop(), st, true)
	if err != nil {
		return fail(err), false
	}
	refreshReviews(ctx, env, ledger)
	a, err := newApplier(ctx, env, ledger)
	if err != nil {
		return fail(err), false
	}
	plan, err := a.Plan(ctx, dir)
	if errors.Is(err, learn.ErrApplied) {
		fmt.Printf("apply: %s is already applied\n", tilde(dir, env.home))
		return 0, false
	}
	if err != nil {
		return fail(err), false
	}
	// A day's reruns live in suffixed directories; their branches carry the
	// suffix too, so a rerun never collides with the branch the day's first
	// apply left for review.
	if base := filepath.Base(dir); runDirRE.MatchString(base) {
		plan.Branch = "learn-" + base
	}
	printRoutes(plan)
	if dryRun {
		for i, repo := range plan.Repos {
			fmt.Printf("would stage %s on branch %s at %s\n", tilde(repo, env.home), plan.Branch, tilde(plan.Worktrees[i], env.home))
		}
		fmt.Printf("\n%s", a.BuildInput(plan, learn.PlannedWorktrees(plan)))
		return 0, true
	}
	if plan.Ready() == 0 {
		fmt.Println("apply: nothing to apply")
	}
	held := map[string]bool{} // skips printRoutes printed; Run adds its own
	for _, r := range plan.Routes {
		if r.Skip != "" {
			held[r.ID] = true
		}
	}
	res, err := a.Run(ctx, plan)
	var perr error
	if res != nil {
		perr = recordApply(ctx, env, st, ledger, plan, res, held)
	}
	if err := errors.Join(err, perr); err != nil {
		return fail(err), false
	}
	return 0, true
}

// learnGates builds the checks the reduce and the apply share (learn.Gates)
// in one place, from the same config, so both hold a proposal back by the
// same rules. The ledger supplies the rules and reviews the checks read.
func learnGates(env *archiveEnv, repos []learn.Repo, taken []string, ledger *learn.Ledger) learn.Gates {
	l := env.settings.Learn
	// Each enabled harness's files, includes followed, for harness scope.
	readers, own := map[string][]string{}, map[string]string{}
	linter := &lint.Linter{Home: env.home}
	for _, h := range env.harnesses {
		readers[h.Name()] = linter.Reach(h.ContextFiles())
		if t := config.DefaultTarget(h.Name(), env.home); t != "" {
			own[h.Name()] = t
		}
	}
	return learn.Gates{
		Readers: readers, Own: own,
		Targets: l.Targets, Repos: repos, Home: env.home, RepoNotes: loop.RepoNotesDir(env.settings),
		NoteHarnesses: config.RepoNoteHarnesses(env.settings.Harnesses),
		Skills:        l.Skills, Bin: l.Bin, Settings: l.Settings,
		Taken: taken, Budget: l.Budget, Public: env.settings.Keep.Public,
		Ledger:                 ledger,
		RequireOwnerEvidence:   !env.noOwnerEvidence,
		RepeatEvidenceSessions: l.RepeatEvidenceSessions,
	}
}

func newApplier(ctx context.Context, env *archiveEnv, ledger *learn.Ledger) (*learn.Applier, error) {
	pub, err := env.publisher(env.settings.Learn.Review)
	if err != nil {
		return nil, fmt.Errorf("learn.review: %w", err)
	}
	taken, err := takenList(ctx, env)
	if err != nil {
		return nil, err
	}
	repos, err := loop.Repos(ctx, env.loop())
	if err != nil {
		return nil, err
	}
	l := env.settings.Learn
	editor, err := env.newEditor()
	var runner model.Runner
	if errors.Is(err, model.ErrNoEditor) {
		// Text mode: the runner gets no tools, and the binary writes the
		// files its answer returns.
		editor = nil
		runner, err = env.newRunner()
	}
	if err != nil {
		return nil, err
	}
	var applier any = editor
	if editor == nil {
		applier = runner
	}
	if err := model.Check(applier, model.Call{Model: l.ApplyModel, Effort: l.ApplyEffort}); err != nil {
		return nil, fmt.Errorf("learn.apply_effort: %w", err)
	}
	return &learn.Applier{
		Gates:  learnGates(env, repos, taken, ledger),
		Editor: editor, Runner: runner, Model: l.ApplyModel, Effort: l.ApplyEffort, Publisher: pub,
		Check: l.Check, Clock: env.clk, Out: os.Stderr,
		OwnerInstructions: extension.Read(env.settings.Extensions["learn-apply"], os.Stderr),
	}, nil
}

// recordApply records what went to review in the ledger, publishes it,
// and prints each outcome and change but the held ones printRoutes
// printed; the error is the publish's.
func recordApply(ctx context.Context, env *archiveEnv, st store.Store, ledger *learn.Ledger, plan *learn.Plan, res *learn.ApplyResult, held map[string]bool) error {
	var perr error
	// What went to review is pending until the owner decides; the next
	// reduce and apply read it from the ledger.
	ledger.RecordReviews(plan, res, env.settings.Learn.Review)
	if serr := ledger.Save(config.LedgerPath(env.home)); serr != nil {
		fmt.Fprintf(os.Stderr, "recall: saving the review ledger: %v\n", serr)
	} else {
		// The pending reviews ride the store ledger too, so they survive
		// losing the local file.
		perr = publishStoreLedger(ctx, env, st, ledger)
	}
	for _, o := range res.Outcomes {
		if !o.Applied && !held[o.Route] {
			fmt.Printf("not applied %s: %s: %s\n", o.Kind, o.Title, o.Detail)
		}
	}
	for _, l := range res.Changes {
		if l.Error != "" {
			fmt.Fprintf(os.Stderr, "recall: %s: %s\n", tilde(l.Repo, env.home), l.Error)
			continue
		}
		fmt.Printf("%s: %s\n", tilde(l.Repo, env.home), l.Where)
	}
	if plan.Ready() > 0 {
		fmt.Printf("apply: %d change(s) for review (%s)\n", len(res.Changes), res.Usage)
	}
	return perr
}
