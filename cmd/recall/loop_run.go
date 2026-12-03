package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// learnRun is the scheduled loop on one host: put new or hand-edited rules
// on the ledger, reduce, and apply what the reduce proposed. done reports
// whether the run settled its period: the reduce had candidates to read,
// and what it proposed applied or there was nothing to apply. A run that
// reduced nothing, or whose proposals were dropped on an already-applied
// directory, shouldn't count as a period's pass.
func learnRun(ctx context.Context, env *archiveEnv, runner model.Runner, outDir string, w reduceWindow, force bool) (code int, done bool) {
	if err := waitingGate(env); err != nil {
		return fail(err), false
	}
	if code := learnRulesSync(ctx, env); code != 0 {
		return code, false
	}
	dir, read, err := reduce(ctx, env, runner, outDir, false, w, force)
	if err != nil {
		return fail(err), false
	}
	md, err := os.ReadFile(filepath.Join(dir, "proposals.md"))
	if err != nil {
		return fail(err), false
	}
	n := len(learn.ParseProposals(string(md)))
	if n == 0 {
		fmt.Println("run: no proposals this time")
		return 0, read
	}
	code, applied := applyRun(ctx, env, dir, false)
	return code, read && applied
}

// waitingGate stops a propose while this machine has observations the
// store lacks.
func waitingGate(env *archiveEnv) error {
	if env.settings.Store.Kind == "fs" {
		return nil
	}
	n, err := store.Waiting(config.PendingDir(env.home), config.UploadedDir(env.home))
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%d objects wait; run `recall sync`", n)
	}
	return nil
}
