package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// noOrigin makes a repo with no remote, one commit on main holding a
// rules file, and returns its resolved path.
func noOrigin(t *testing.T) string {
	t.Helper()
	isolate(t)
	repo := Resolve(t.TempDir())
	run(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte("# rules\n\n- one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "add", "-A")
	run(t, repo, "commit", "-q", "-m", "seed")
	return repo
}

// stageRule commits one new rule on branch through a worktree and returns
// what the apply would record.
func stageRule(t *testing.T, repo, branch, rule string) Published {
	t.Helper()
	ctx := context.Background()
	w, err := GitDirs(nil).AddWorktree(ctx, repo, filepath.Join(t.TempDir(), "wt"), branch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "CLAUDE.md"), []byte("# rules\n\n- one\n- "+rule+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head, err := w.CommitPaths(ctx, "add: "+rule, []string{"CLAUDE.md"}, nil)
	if err != nil || head == "" {
		t.Fatalf("commit %q, %v", head, err)
	}
	if err := w.Remove(ctx, true); err != nil {
		t.Fatal(err)
	}
	return Published{Where: "branch " + branch, Repo: repo, Branch: branch, Base: w.Base, Commit: head}
}

// In a repo with no origin, checking the review branch out to read it is
// not a merge.
func TestBranchVerdictNoOriginCheckedOut(t *testing.T) {
	ctx := context.Background()
	repo := noOrigin(t)
	rule := "Run the linter before every commit in this repo."
	p := stageRule(t, repo, "learn-x", rule)
	t.Logf("recorded base = %q", p.Base)
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Pending {
		t.Fatalf("before the owner looks: %s, %v; want pending", v, err)
	}
	run(t, repo, "checkout", "-q", "learn-x") // the owner reads the proposal
	v, _, err := (Branch{}).Verdict(ctx, p)
	if err != nil || v != Pending {
		t.Errorf("with the review branch checked out: verdict %s, %v; want pending", v, err)
	}
	if landed, ok := GitDirs(nil).RuleLanded(ctx, p, rule, MergeRange{}); landed {
		t.Errorf("with the review branch checked out: RuleLanded = %v, %v; want not landed", landed, ok)
	}
}

// In a repo with no origin, a merged proposal stays merged when the owner
// is on another branch at the time recall asks.
func TestBranchVerdictNoOriginMergedThenSwitched(t *testing.T) {
	ctx := context.Background()
	repo := noOrigin(t)
	run(t, repo, "branch", "-q", "feature") // an older branch of the owner's
	rule := "Run the linter before every commit in this repo."
	p := stageRule(t, repo, "learn-x", rule)
	run(t, repo, "merge", "-q", "--no-edit", "learn-x") // into main
	run(t, repo, "branch", "-q", "-d", "learn-x")
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Merged {
		t.Fatalf("on main after the merge: %s, %v; want merged", v, err)
	}
	run(t, repo, "checkout", "-q", "feature")
	v, _, err := (Branch{}).Verdict(ctx, p)
	if err != nil || v != Merged {
		t.Errorf("on another branch after the merge: verdict %s, %v; want merged", v, err)
	}
}

// The branch the apply started from was merged and deleted since: a
// proposal merged after it reads merged, not closed.
func TestBranchVerdictNoOriginBaseGone(t *testing.T) {
	ctx := context.Background()
	repo := noOrigin(t)
	run(t, repo, "checkout", "-q", "-b", "feature") // what the owner is on at the apply
	p := stageRule(t, repo, "learn-x", "Run the linter before every commit in this repo.")
	if p.Base != "feature" {
		t.Fatalf("recorded base = %q, want feature", p.Base)
	}
	run(t, repo, "checkout", "-q", "main")
	run(t, repo, "merge", "-q", "--no-edit", "feature")
	run(t, repo, "branch", "-q", "-d", "feature")
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Pending {
		t.Fatalf("before the merge: %s, %v; want pending", v, err)
	}
	run(t, repo, "checkout", "-q", "learn-x") // the owner reads the proposal
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Pending {
		t.Errorf("with the review branch checked out: %s, %v; want pending", v, err)
	}
	run(t, repo, "checkout", "-q", "main")
	run(t, repo, "merge", "-q", "--no-edit", "learn-x")
	run(t, repo, "branch", "-q", "-d", "learn-x")
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Merged {
		t.Errorf("after the merge, with the base branch gone: %s, %v; want merged", v, err)
	}
}

// A review recorded with HEAD as its base, as a detached HEAD records it,
// isn't merged by checking its branch out.
func TestBranchVerdictHeadBaseCheckedOut(t *testing.T) {
	ctx := context.Background()
	repo := noOrigin(t)
	p := stageRule(t, repo, "learn-x", "Run the linter before every commit in this repo.")
	p.Base = "HEAD"
	run(t, repo, "checkout", "-q", "learn-x") // the owner reads the proposal
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Pending {
		t.Errorf("with the review branch checked out: %s, %v; want pending", v, err)
	}
	run(t, repo, "checkout", "-q", "main")
	run(t, repo, "merge", "-q", "--no-edit", "learn-x")
	run(t, repo, "branch", "-q", "-d", "learn-x")
	if v, _, err := (Branch{}).Verdict(ctx, p); err != nil || v != Merged {
		t.Errorf("on main after the merge: %s, %v; want merged", v, err)
	}
}

// With an origin whose default branch can't be told, the review branch
// starts from the checked-out one, and no pull request opens on it.
func TestPRRefusesABaseThatIsNotOrigins(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	origin := run(t, live, "remote", "get-url", "origin")
	run(t, origin, "branch", "-m", "main", "trunk")
	run(t, origin, "symbolic-ref", "HEAD", "refs/heads/gone") // names no branch
	run(t, live, "config", "remote.origin.followRemoteHEAD", "never")
	run(t, live, "fetch", "-q", "--prune", "origin")
	run(t, live, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	run(t, live, "checkout", "-q", "-b", "trunk", "origin/trunk")
	// Local work that was never pushed.
	if err := os.WriteFile(filepath.Join(live, "draft.md"), []byte("unpushed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, live, "add", "draft.md")
	run(t, live, "commit", "-q", "-m", "unpushed draft")
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	if w.Remote != "origin" || w.Base != "trunk" {
		t.Fatalf("remote %q, base %q; want origin and the checked-out trunk", w.Remote, w.Base)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "CLAUDE.md"), []byte("# rules\n\n- one\n- two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CommitPaths(ctx, "add: two", []string{"CLAUDE.md"}, nil); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\ncat >/dev/null\necho ran >"+ran+"\necho https://example.com/you/example/pull/1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if where, err := (&PR{GH: gh}).Publish(ctx, Change{Worktree: w, Title: "t", Body: "b"}); err == nil {
		t.Errorf("a pull request opened at %s against the checked-out branch", where)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("gh ran")
	}
	if got := run(t, origin, "branch", "--list", "learn-x"); got != "" {
		t.Errorf("the review branch was pushed, unpushed commit included: %s", got)
	}
}
