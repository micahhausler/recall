package learn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A run whose context ends while the model runs still removes its
// worktrees and branches, so a retry can add them again.
func TestApplyCleansUpAfterItsDeadline(t *testing.T) {
	f := newApplyFixture(t, mixedProposals)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.editor.Apply = func(string, []string) (string, error) {
		cancel() // as a passed deadline does
		return "", errors.New("no answer after 30m0s")
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.applier.Run(ctx, plan); err == nil {
		t.Fatal("run succeeded")
	}
	for i, repo := range plan.Repos {
		if out := gitIn(t, repo, "branch", "--list", plan.Branch); out != "" {
			t.Errorf("%s: branch kept after a failed run: %s", filepath.Base(repo), out)
		}
		if _, err := os.Stat(plan.Worktrees[i]); !os.IsNotExist(err) {
			t.Errorf("%s: worktree kept after a failed run", filepath.Base(repo))
		}
	}
	if _, err := os.Stat(filepath.Join(f.run, "apply.json")); !os.IsNotExist(err) {
		t.Error("apply.json written for a failed run")
	}
	// The retry, from the same proposals.md.
	f.editor.Apply = fakeApply("edited")
	plan, err = f.applier.Plan(context.Background(), f.run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.applier.Run(context.Background(), plan); err != nil {
		t.Errorf("the retry failed: %v", err)
	}
}

// A run whose context ends as the model answers commits nothing, and
// removes its worktrees and branches.
func TestApplyCleansUpWhenTheDeadlinePassesAsTheModelAnswers(t *testing.T) {
	f := newApplyFixture(t, mixedProposals)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answer := fakeApply("edited")
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		defer cancel() // as a passed deadline does
		return answer(input, dirs)
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.applier.Run(ctx, plan); err == nil {
		t.Fatal("run succeeded")
	}
	for i, repo := range plan.Repos {
		if out := gitIn(t, repo, "branch", "--list", plan.Branch); out != "" {
			t.Errorf("%s: branch kept after a failed run: %s", filepath.Base(repo), out)
		}
		if _, err := os.Stat(plan.Worktrees[i]); !os.IsNotExist(err) {
			t.Errorf("%s: worktree kept after a failed run", filepath.Base(repo))
		}
	}
	if _, err := os.Stat(filepath.Join(f.run, "apply.json")); !os.IsNotExist(err) {
		t.Error("apply.json written for a failed run")
	}
	// The retry, from the same proposals.md.
	f.editor.Apply = fakeApply("edited")
	plan, err = f.applier.Plan(context.Background(), f.run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.applier.Run(context.Background(), plan); err != nil {
		t.Errorf("the retry failed: %v", err)
	}
}
