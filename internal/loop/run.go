package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/store"
)

// RunResult is how a propose settled.
type RunResult struct {
	// Done reports whether the run settled its period: the reduce had
	// candidates to read, and what it proposed applied or there was nothing
	// to apply. A run that reduced nothing, whose proposals were dropped on
	// an already-applied directory, or that left some unplaced shouldn't
	// count as a period's pass.
	Done     bool
	Unplaced Unplaced
}

// Run is the scheduled loop on one host: put new or hand-edited rules on
// the ledger, reduce, and apply what the reduce proposed.
func Run(ctx context.Context, env *Env, o ReduceOptions) (RunResult, error) {
	ctx, release, err := env.lock(ctx)
	if err != nil {
		return RunResult{}, err
	}
	defer release()
	env = env.locked()
	// an unknown learn.review stops before any model call
	if env.Publisher != nil {
		if _, err := env.Publisher(env.Settings.Learn.Review); err != nil {
			return RunResult{}, fmt.Errorf("learn.review: %w", err)
		}
	}
	if err := Waiting(env); err != nil {
		return RunResult{}, err
	}
	in, err := env.inputs(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if err := in.rulesSync(ctx); err != nil {
		return RunResult{}, err
	}
	o.DryRun = false
	if err := Waiting(env); err != nil {
		return RunResult{}, err
	}
	red, err := in.reduce(ctx, o)
	if err != nil {
		return RunResult{}, err
	}
	md, err := os.ReadFile(filepath.Join(red.Dir, "proposals.md"))
	if err != nil {
		return RunResult{}, err
	}
	if len(learn.ParseProposals(string(md))) == 0 {
		env.emit(NoProposals{})
		return RunResult{Done: red.Read}, nil
	}
	res, err := in.apply(ctx, red.Dir, false)
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Done: red.Read && res.Done, Unplaced: res.Unplaced}, nil
}

// Waiting stops a propose while this machine has observations the store
// lacks.
func Waiting(env *Env) error {
	if env.Settings.Store.Kind == "fs" {
		return nil
	}
	n, err := store.Waiting(config.PendingDir(env.Home), config.UploadedDir(env.Home))
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%d objects wait; run `recall sync`", n)
	}
	return nil
}
