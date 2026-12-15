package loop

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/extension"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/lint"
	"github.com/micahhausler/recall/internal/model"
)

// ApplyResult is how an apply settled.
type ApplyResult struct {
	Done     bool   // applied, or nothing to apply, with nothing unplaced
	Already  bool   // an earlier apply finished this run
	Input    string // dry run only
	Unplaced Unplaced
}

// Apply applies one reduce run. Done reports whether the run is settled:
// it applied, or there was genuinely nothing to apply; a run an earlier
// apply already finished is not this run's success, so a caller pacing
// itself by the result never counts a dropped run as done. Neither is a run
// with proposals held back for where their files are: the rest applied, and
// Unplaced names those paths.
func Apply(ctx context.Context, env *Env, dir string, dryRun bool) (ApplyResult, error) {
	if !dryRun {
		var release func()
		var err error
		if ctx, release, err = env.lock(ctx); err != nil {
			return ApplyResult{}, err
		}
		defer release()
	}
	in, err := env.inputs(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	in.readOnly = dryRun
	return in.apply(ctx, dir, dryRun)
}

func (in *inputs) apply(ctx context.Context, dir string, dryRun bool) (ApplyResult, error) {
	env := in.env
	// Strict: an apply publishes proposals the pending reviews don't
	// already cover, so a review missed here re-publishes one (SyncedLedger).
	ledger, err := in.syncedLedger(ctx, true)
	if err != nil {
		return ApplyResult{}, err
	}
	refreshReviews(ctx, env, ledger)
	a, err := in.newApplier(ctx, ledger)
	if err != nil {
		return ApplyResult{}, err
	}
	plan, err := a.Plan(ctx, dir)
	if errors.Is(err, learn.ErrApplied) {
		env.emit(AlreadyApplied{Dir: dir})
		return ApplyResult{Already: true}, nil
	}
	if err != nil {
		return ApplyResult{}, err
	}
	// A day's reruns live in suffixed directories; their branches carry the
	// suffix too, so a rerun never collides with the branch the day's first
	// apply left for review.
	day := plan.Date
	if base := filepath.Base(dir); runDirRE.MatchString(base) {
		day = base
	}
	plan.Branch = learnBranch(env.Settings.Host, day)
	env.emit(Planned{Plan: plan})
	if dryRun {
		for i, repo := range plan.Repos {
			env.emit(WouldStage{Repo: repo, Branch: plan.Branch, Worktree: plan.Worktrees[i]})
		}
		return ApplyResult{Done: true, Input: a.BuildInput(plan, learn.PlannedWorktrees(plan))}, nil
	}
	if plan.Ready() == 0 {
		env.emit(NothingToApply{})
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
		perr = recordApply(ctx, in, ledger, plan, res, held)
	}
	if err := errors.Join(err, perr); err != nil {
		return ApplyResult{}, err
	}
	var un Unplaced
	if un.NoCheckout, un.Untracked, un.Proposals = plan.Unplaced(); un.Proposals > 0 {
		env.emit(un)
	}
	return ApplyResult{Done: un.Proposals == 0, Unplaced: un}, nil
}

// gates builds the checks the reduce and the apply share (learn.Gates)
// in one place, from the same config, so both hold a proposal back by the
// same rules. The ledger supplies the rules and reviews the checks read.
func gates(env *Env, repos []learn.Repo, taken []string, ledger *learn.Ledger) learn.Gates {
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
		Targets: l.Targets, Repos: repos, Home: env.Home, RepoNotes: RepoNotesDir(env.Settings),
		Git:           GitDirs(env.Settings),
		Layout:        RepoLayout(),
		NoteHarnesses: config.RepoNoteHarnesses(env.Settings.Harnesses),
		Skills:        l.Skills, Bin: l.Bin, Settings: l.Settings,
		Taken: taken, Budget: l.Budget, Public: env.Settings.Keep.Public,
		Ledger:                 ledger,
		RequireOwnerEvidence:   !env.NoOwnerEvidence,
		RepeatEvidenceSessions: l.RepeatEvidenceSessions,
	}
}

func (in *inputs) newApplier(ctx context.Context, ledger *learn.Ledger) (*learn.Applier, error) {
	env := in.env
	pub, err := env.Publisher(env.Settings.Learn.Review)
	if err != nil {
		return nil, fmt.Errorf("learn.review: %w", err)
	}
	taken, err := in.Taken(ctx)
	if err != nil {
		return nil, err
	}
	repos, err := in.Repos(ctx)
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
func recordApply(ctx context.Context, in *inputs, ledger *learn.Ledger, plan *learn.Plan, res *learn.ApplyResult, held map[string]bool) error {
	env := in.env
	var perr error
	// What went to review is pending until the owner decides; the next
	// reduce and apply read it from the ledger.
	ledger.RecordReviews(plan, res, env.Settings.Learn.Review)
	if serr := ledger.Save(config.LedgerPath(env.Home)); serr != nil {
		env.emit(LedgerSaveFailed{Err: serr})
	} else {
		// The pending reviews ride the store ledger too, so they survive
		// losing the local file.
		perr = publishLedger(ctx, in, ledger)
	}
	env.emit(Applied{Plan: plan, Result: res, Held: held})
	return perr
}

// learnBranch names an apply's branch after the machine and the run, so two
// machines that propose to one repo the same day never share a branch.
func learnBranch(host, day string) string {
	h := strings.Trim(branchUnsafe.ReplaceAllString(host, "-"), "-")
	if h == "" {
		return "learn-" + day
	}
	return "learn-" + h + "-" + day
}

// branchUnsafe is a run of characters a branch name segment leaves out.
var branchUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
