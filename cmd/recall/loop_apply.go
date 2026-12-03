package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/extension"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/lint"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// ApplyResult is how an apply settled.
type ApplyResult struct {
	Done    bool   // applied, or nothing to apply
	Already bool   // an earlier apply finished this run
	Input   string // dry run only
}

// Apply applies one reduce run. Done reports whether the run is settled:
// it applied, or there was genuinely nothing to apply; a run an earlier
// apply already finished is not this run's success, so a caller pacing
// itself by the result never counts a dropped run as done.
func Apply(ctx context.Context, env *loop.Env, dir string, dryRun bool) (ApplyResult, error) {
	st, err := env.OpenStore(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	// Strict: an apply publishes proposals the pending reviews don't
	// already cover, so a review missed here re-publishes one (SyncedLedger).
	ledger, err := loop.SyncedLedger(ctx, env, st, true)
	if err != nil {
		return ApplyResult{}, err
	}
	refreshReviews(ctx, env, ledger)
	a, err := newApplier(ctx, env, ledger)
	if err != nil {
		return ApplyResult{}, err
	}
	plan, err := a.Plan(ctx, dir)
	if errors.Is(err, learn.ErrApplied) {
		env.Emit(loop.AlreadyApplied{Dir: dir})
		return ApplyResult{Already: true}, nil
	}
	if err != nil {
		return ApplyResult{}, err
	}
	// A day's reruns live in suffixed directories; their branches carry the
	// suffix too, so a rerun never collides with the branch the day's first
	// apply left for review.
	if base := filepath.Base(dir); runDirRE.MatchString(base) {
		plan.Branch = "learn-" + base
	}
	env.Emit(loop.Planned{Plan: plan})
	if dryRun {
		for i, repo := range plan.Repos {
			env.Emit(loop.WouldStage{Repo: repo, Branch: plan.Branch, Worktree: plan.Worktrees[i]})
		}
		return ApplyResult{Done: true, Input: a.BuildInput(plan, learn.PlannedWorktrees(plan))}, nil
	}
	if plan.Ready() == 0 {
		env.Emit(loop.NothingToApply{})
	}
	held := map[string]bool{} // skips Planned reported; Run adds its own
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
		return ApplyResult{}, err
	}
	return ApplyResult{Done: true}, nil
}

// gates builds the checks the reduce and the apply share (learn.Gates)
// in one place, from the same config, so both hold a proposal back by the
// same rules. The ledger supplies the rules and reviews the checks read.
func gates(env *loop.Env, repos []learn.Repo, taken []string, ledger *learn.Ledger) learn.Gates {
	l := env.Settings.Learn
	// Each enabled harness's files, includes followed, for harness scope.
	readers, own := map[string][]string{}, map[string]string{}
	linter := &lint.Linter{Home: env.Home}
	for _, h := range env.Harnesses {
		readers[h.Name()] = linter.Reach(h.ContextFiles())
		if t := config.DefaultTarget(h.Name(), env.Home); t != "" {
			own[h.Name()] = t
		}
	}
	return learn.Gates{
		Readers: readers, Own: own,
		Targets: l.Targets, Repos: repos, Home: env.Home, RepoNotes: loop.RepoNotesDir(env.Settings),
		NoteHarnesses: config.RepoNoteHarnesses(env.Settings.Harnesses),
		Skills:        l.Skills, Bin: l.Bin, Settings: l.Settings,
		Taken: taken, Budget: l.Budget, Public: env.Settings.Keep.Public,
		Ledger:                 ledger,
		RequireOwnerEvidence:   !env.NoOwnerEvidence,
		RepeatEvidenceSessions: l.RepeatEvidenceSessions,
	}
}

func newApplier(ctx context.Context, env *loop.Env, ledger *learn.Ledger) (*learn.Applier, error) {
	pub, err := env.Publisher(env.Settings.Learn.Review)
	if err != nil {
		return nil, fmt.Errorf("learn.review: %w", err)
	}
	taken, err := takenList(ctx, env)
	if err != nil {
		return nil, err
	}
	repos, err := loop.Repos(ctx, env)
	if err != nil {
		return nil, err
	}
	l := env.Settings.Learn
	editor, err := env.NewEditor()
	var runner model.Runner
	if errors.Is(err, model.ErrNoEditor) {
		// Text mode: the runner gets no tools, and the binary writes the
		// files its answer returns.
		editor = nil
		runner, err = env.NewRunner()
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
		Gates:  gates(env, repos, taken, ledger),
		Editor: editor, Runner: runner, Model: l.ApplyModel, Effort: l.ApplyEffort, Publisher: pub,
		Check: l.Check, Clock: env.Clock, Out: env.Log,
		OwnerInstructions: extension.Read(env.Settings.Extensions["learn-apply"], env.Log),
	}, nil
}

// recordApply records what went to review in the ledger, publishes it,
// and reports each outcome and change but the held ones Planned
// reported; the error is the publish's.
func recordApply(ctx context.Context, env *loop.Env, st store.Store, ledger *learn.Ledger, plan *learn.Plan, res *learn.ApplyResult, held map[string]bool) error {
	var perr error
	// What went to review is pending until the owner decides; the next
	// reduce and apply read it from the ledger.
	ledger.RecordReviews(plan, res, env.Settings.Learn.Review)
	if serr := ledger.Save(config.LedgerPath(env.Home)); serr != nil {
		env.Emit(loop.LedgerSaveFailed{Err: serr})
	} else {
		// The pending reviews ride the store ledger too, so they survive
		// losing the local file.
		perr = publishLedger(ctx, env, st, ledger)
	}
	env.Emit(loop.Applied{Plan: plan, Result: res, Held: held})
	return perr
}
