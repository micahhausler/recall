package loop

import (
	"context"
	"fmt"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/extension"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/model"
)

// Window is --window: days back, or every observation; zero is learn.retire_days.
type Window struct {
	Days int
	All  bool
}

// ReduceOptions are one reduce's runner and flags.
type ReduceOptions struct {
	Runner model.Runner
	OutDir string // "" is a fresh run directory under RunRoot
	Window Window
	DryRun bool
	Force  bool
	// ReduceDeadline and ApplyDeadline, when set, bound Run's two parts:
	// the rules sync and the reduce, then the apply.
	ReduceDeadline, ApplyDeadline time.Duration
	// Beat, when set, hears each of Run's parts start, so a caller that
	// holds the state lock keeps it fresh.
	Beat func()
}

// ReduceResult is where a reduce landed.
type ReduceResult struct {
	Dir   string // "" for a dry run
	Input string // dry run only
	Read  bool   // the reduce had candidates to read
}

// Reduce runs the reduce into o.OutDir. The store is opened once here and
// threaded through the gate, the reducer, and the ledger publish.
func Reduce(ctx context.Context, env *Env, o ReduceOptions) (ReduceResult, error) {
	if !o.DryRun {
		var release func()
		var err error
		if ctx, release, err = env.lock(ctx); err != nil {
			return ReduceResult{}, err
		}
		defer release()
	}
	if err := Waiting(env); err != nil {
		return ReduceResult{}, err
	}
	in, err := env.inputs(ctx)
	if err != nil {
		return ReduceResult{}, err
	}
	in.readOnly = o.DryRun
	return in.reduce(ctx, o)
}

func (in *inputs) reduce(ctx context.Context, o ReduceOptions) (ReduceResult, error) {
	env := in.env
	if err := proposerGate(ctx, in, o.Force); err != nil {
		return ReduceResult{}, err
	}
	r, window, err := in.newReducer(ctx, o.Runner, o.Window)
	if err != nil {
		return ReduceResult{}, err
	}
	if o.DryRun {
		return ReduceResult{Input: r.BuildInput(window)}, nil
	}
	if err := checkProposerWrites(ctx, in); err != nil {
		return ReduceResult{}, err
	}
	outDir := o.OutDir
	if outDir == "" {
		outDir = FreshRunDir(RunRoot(env.Home), env.Clock.Now())
	}
	proposals, usage, err := r.Run(ctx, window, outDir)
	if err != nil {
		return ReduceResult{}, err
	}
	// The ledger's relevance dates moved with the window's rule hits, and
	// the candidates the proposals cited are now used.
	if err := r.Ledger.Save(config.LedgerPath(env.Home)); err != nil {
		return ReduceResult{}, err
	}
	// The store gets the result as a new ledger version, so every other
	// host's next map judges against these rules and ids.
	perr := publishLedger(ctx, in, r.Ledger)
	if err := r.Candidates.Save(config.CandidatesPath(env.Home)); err != nil {
		return ReduceResult{}, err
	}
	env.emit(Reduced{Proposals: proposals, Usage: usage})
	if perr != nil {
		return ReduceResult{}, perr
	}
	return ReduceResult{Dir: outDir, Read: r.OpenCandidates > 0}, nil
}

// newReducer loads what a reduce reads: the ledger with its rule hits and
// review verdicts, the candidate ledger, and every host's observations.
// A nil runner is a listing that proposes nothing, so it skips the taken
// names, which cost a harness start. w is --window.
func (in *inputs) newReducer(ctx context.Context, runner model.Runner, w Window) (*learn.Reducer, []learn.SessionObservations, error) {
	env, st := in.env, in.st
	if l := env.Settings.Learn; runner != nil {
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
	ledger, window, err := in.ledgerAndHits(ctx, true)
	if err != nil {
		return nil, nil, err
	}
	refreshReviews(ctx, env, ledger)
	candidates, err := learn.LoadCandidates(config.CandidatesPath(env.Home))
	if err != nil {
		return nil, nil, err
	}
	repos, err := in.Repos(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range env.Settings.Learn.Evidence {
		w, err := learn.ListObservations(ctx, st, learn.EvidenceHarness(name))
		if err != nil {
			return nil, nil, err
		}
		window = append(window, w...)
	}
	var taken []string
	if runner != nil {
		if taken, err = in.Taken(ctx); err != nil {
			return nil, nil, err
		}
	}
	if lists, err := in.Window(ctx); err == nil {
		unobservedHosts(ctx, env, st, lists.byHarness)
	}
	r := &learn.Reducer{
		Gates:  gates(env, repos, taken, ledger),
		Runner: runner, Model: env.Settings.Learn.ProposeModel, Effort: env.Settings.Learn.ProposeEffort,
		RetireDays: env.Settings.Learn.RetireDays,
		WindowDays: w.Days, AllWindow: w.All,
		Clock: env.Clock, Out: env.Out,
		Candidates:        candidates,
		OwnerInstructions: extension.Read(env.Settings.Extensions["learn-reduce"], env.Log),
		Redact:            env.Settings.Archive.Redact,
	}
	if runner != nil && env.Settings.Learn.Replay {
		// Replays run headless with no tools on the map model, the one that
		// reads sessions, in the run's own directory under the state root.
		r.Replay = &learn.Replayer{Runner: runner, Model: env.Settings.Learn.ObserveModel, Effort: env.Settings.Learn.ObserveEffort,
			Load: sessionLoader(env), Redact: env.Settings.Archive.Redact, Out: env.Log}
	}
	return r, window, nil
}

// sessionLoader finds one session's events on this machine, for a replay.
// A session from another host, or one whose transcript is gone, isn't here.
// The sessions are listed once, on the first call.
func sessionLoader(env *Env) learn.SessionLoader {
	type place struct {
		h    harness.Harness
		path string
	}
	var index map[string]map[string]place
	return func(harnessName, session string) ([]events.Event, bool) {
		if index == nil {
			index = map[string]map[string]place{}
			for _, h := range env.Harnesses {
				sessions, err := h.Sessions()
				if err != nil {
					continue
				}
				ids := index[h.Name()]
				if ids == nil {
					ids = map[string]place{}
					index[h.Name()] = ids
				}
				for _, s := range onePerSession(h, sessions) {
					if id, ok := h.SessionID(s.Path); ok {
						if _, dup := ids[id]; !dup {
							ids[id] = place{h, s.Path}
						}
					}
				}
			}
		}
		p, ok := index[harnessName][session]
		if !ok {
			return nil, false
		}
		evs, err := p.h.ReadSessionFile(p.path, env.Settings.Host)
		if err != nil {
			return nil, false
		}
		return evs, true
	}
}

// Candidates is the candidates as the reduce would read them. It saves
// nothing but the local copy of the objects it reads, so new candidates
// get their ids when a reduce runs.
func Candidates(ctx context.Context, env *Env) (string, error) {
	in, err := env.inputs(ctx)
	if err != nil {
		return "", err
	}
	in.readOnly = true
	r, window, err := in.newReducer(ctx, nil, Window{})
	if err != nil {
		return "", err
	}
	return r.CandidatesText(window), nil
}
