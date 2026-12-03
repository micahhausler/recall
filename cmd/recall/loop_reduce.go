package main

import (
	"context"
	"fmt"
	"os"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/extension"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// reduceWindow is --window: days back, or every observation; zero is learn.retire_days.
type reduceWindow struct {
	days int
	all  bool
}

// reduce runs the reduce into outDir and returns that directory; a dry run
// prints the input and returns "". read reports whether the reduce had any
// candidates to read. The store is opened once here and threaded through
// the gate, the reducer, and the ledger publish.
func reduce(ctx context.Context, env *archiveEnv, runner model.Runner, outDir string, dryRun bool, w reduceWindow, force bool) (dir string, read bool, err error) {
	if err := waitingGate(env); err != nil {
		return "", false, err
	}
	st, _, err := openStore(ctx, env)
	if err != nil {
		return "", false, err
	}
	if err := reducerGate(ctx, env, st, force); err != nil {
		return "", false, err
	}
	r, window, err := newReducer(ctx, env, st, runner, w)
	if err != nil {
		return "", false, err
	}
	if dryRun {
		fmt.Print(r.BuildInput(window))
		return "", false, nil
	}
	if err := checkReducerWrites(ctx, env, st); err != nil {
		return "", false, err
	}
	if outDir == "" {
		outDir = freshRunDir(learnStateRoot(env), env.clk.Now())
	}
	proposals, usage, err := r.Run(ctx, window, outDir)
	if err != nil {
		return "", false, err
	}
	// The ledger's relevance dates moved with the window's rule hits, and
	// the candidates the proposals cited are now used.
	if err := r.Ledger.Save(config.LedgerPath(env.home)); err != nil {
		return "", false, err
	}
	// The store gets the result as a new ledger version, so every other
	// host's next map judges against these rules and ids.
	perr := publishStoreLedger(ctx, env, st, r.Ledger)
	if err := r.Candidates.Save(config.CandidatesPath(env.home)); err != nil {
		return "", false, err
	}
	fmt.Printf("proposals: %s (input beside it) (%s)\n", tilde(proposals, env.home), usage)
	if perr != nil {
		return "", false, perr
	}
	return outDir, r.OpenCandidates > 0, nil
}

// newReducer loads what a reduce reads: the ledger with its rule hits and
// review verdicts, the candidate ledger, and every host's observations.
// A nil runner is a listing that proposes nothing, so it skips the taken
// names, which cost a harness start. w is --window.
func newReducer(ctx context.Context, env *archiveEnv, st store.Store, runner model.Runner, w reduceWindow) (*learn.Reducer, []learn.SessionObservations, error) {
	if l := env.settings.Learn; runner != nil {
		if err := model.Check(runner, model.Call{Model: l.ProposeModel, Effort: l.ProposeEffort}); err != nil {
			return nil, nil, fmt.Errorf("learn.propose_effort: %w", err)
		}
		if l.Replay {
			if err := model.Check(runner, model.Call{Model: l.ObserveModel, Effort: l.ObserveEffort}); err != nil {
				return nil, nil, fmt.Errorf("learn.observe_effort: %w", err)
			}
		}
	}
	// Strict: a reduce proposes against the pending reviews, so a review
	// missed here re-proposes a change that is still open (SyncedLedger).
	ledger, window, err := loadLedgerAndHits(ctx, env, st, true)
	if err != nil {
		return nil, nil, err
	}
	refreshReviews(ctx, env, ledger)
	candidates, err := learn.LoadCandidates(config.CandidatesPath(env.home))
	if err != nil {
		return nil, nil, err
	}
	repos, err := loop.Repos(ctx, env.loop())
	if err != nil {
		return nil, nil, err
	}
	for _, name := range env.settings.Learn.Evidence {
		w, err := learn.ListObservations(ctx, st, learn.EvidenceHarness(name))
		if err != nil {
			return nil, nil, err
		}
		window = append(window, w...)
	}
	var taken []string
	if runner != nil {
		if taken, err = takenList(ctx, env); err != nil {
			return nil, nil, err
		}
	}
	loop.UnobservedHosts(ctx, env.loop(), st)
	r := &learn.Reducer{
		Gates:  learnGates(env, repos, taken, ledger),
		Runner: runner, Model: env.settings.Learn.ProposeModel, Effort: env.settings.Learn.ProposeEffort,
		RetireDays: env.settings.Learn.RetireDays,
		WindowDays: w.days, AllWindow: w.all,
		Clock: env.clk, Out: os.Stdout,
		Candidates:        candidates,
		OwnerInstructions: extension.Read(env.settings.Extensions["learn-reduce"], os.Stderr),
		Redact:            env.settings.Archive.Redact,
	}
	if runner != nil && env.settings.Learn.Replay {
		// Replays run headless with no tools on the map model, the one that
		// reads sessions, in the run's own directory under the state root.
		r.Replay = &learn.Replayer{Runner: runner, Model: env.settings.Learn.ObserveModel, Effort: env.settings.Learn.ObserveEffort,
			Load: sessionLoader(env), Redact: env.settings.Archive.Redact, Out: os.Stderr}
	}
	return r, window, nil
}

// sessionLoader finds one session's events on this machine, for a replay.
// A session from another host, or one whose transcript is gone, isn't here.
func sessionLoader(env *archiveEnv) learn.SessionLoader {
	return func(harnessName, session string) ([]events.Event, bool) {
		for _, h := range env.harnesses {
			if h.Name() != harnessName {
				continue
			}
			sessions, err := h.Sessions()
			if err != nil {
				return nil, false
			}
			for _, s := range sessions {
				if id, ok := h.SessionID(s.Path); ok && id == session {
					evs, err := h.ReadSessionFile(s.Path, env.settings.Host)
					if err != nil {
						return nil, false
					}
					return evs, true
				}
			}
		}
		return nil, false
	}
}

// learnCandidates prints the candidates as the reduce would read them. It
// saves nothing, so new candidates get their ids when a reduce runs.
func learnCandidates(ctx context.Context, env *archiveEnv) int {
	st, _, err := openStore(ctx, env)
	if err != nil {
		return fail(err)
	}
	r, window, err := newReducer(ctx, env, st, nil, reduceWindow{})
	if err != nil {
		return fail(err)
	}
	fmt.Print(r.CandidatesText(window))
	return 0
}
