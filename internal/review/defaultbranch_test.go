package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// origin's default branch was renamed and the old one pruned: the recorded
// origin/HEAD names a ref that is gone.
func TestAddWorktreeDanglingOriginHead(t *testing.T) {
	for _, renamed := range []string{"master", "trunk"} {
		t.Run("main to "+renamed, func(t *testing.T) {
			ctx := context.Background()
			live := clone(t)
			run(t, live, "remote", "set-head", "origin", "main")
			origin := run(t, live, "remote", "get-url", "origin")
			run(t, origin, "branch", "-m", "main", renamed)
			run(t, origin, "symbolic-ref", "HEAD", "refs/heads/"+renamed)
			run(t, live, "fetch", "-q", "--prune", "origin")
			if got := run(t, live, "symbolic-ref", "refs/remotes/origin/HEAD"); got != "refs/remotes/origin/main" {
				t.Fatalf("origin/HEAD = %s; the fetch already followed the rename", got)
			}
			w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
			if err != nil {
				t.Fatalf("AddWorktree: %v", err)
			}
			if w.Base != "origin/"+renamed || w.BaseBranch() != renamed {
				t.Errorf("base = %s, want origin/%s", w.Base, renamed)
			}
		})
	}
}

// origin's HEAD was never recorded, as after git init and git remote add on
// a git that doesn't record it at fetch, and its default branch is neither
// main nor master.
func TestAddWorktreeUnrecordedOriginHead(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	origin := run(t, live, "remote", "get-url", "origin")
	run(t, origin, "branch", "-m", "main", "trunk")
	run(t, origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
	run(t, live, "config", "remote.origin.followRemoteHEAD", "never")
	run(t, live, "update-ref", "-d", "refs/remotes/origin/main")
	run(t, live, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	// Local work that was never pushed.
	if err := os.WriteFile(filepath.Join(live, "draft.md"), []byte("unpushed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, live, "add", "draft.md")
	run(t, live, "commit", "-q", "-m", "unpushed draft")
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}
	if w.Base != "origin/trunk" || w.BaseBranch() != "trunk" {
		t.Errorf("base = %q, base branch = %q; want origin/trunk and trunk", w.Base, w.BaseBranch())
	}
	if _, err := os.Stat(filepath.Join(w.Dir, "draft.md")); err == nil {
		t.Error("the review branch starts from the checked-out branch, unpushed commit included")
	}
}
