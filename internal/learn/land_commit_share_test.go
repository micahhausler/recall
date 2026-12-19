package learn

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/review"
)

// A proposal whose file an earlier commit carried shares that commit, not
// the commit of the proposal just before it.
func TestSharedCommitIsTheOneThatCarriedTheFile(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "ctx", map[string]string{"a.md": "- one\n", "b.md": "- two\n"})
	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### add: Branch first\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Branch before committing.\n\n"+
		"### add: Quote globs\n- target: "+filepath.Join(repo, "b.md")+"\n- rule: Quote every glob in zsh.\n\n"+
		"### add: Rebase, never merge\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Rebase onto the default branch.\n")
	a := &Applier{Layout: testLayout, Publisher: &review.Fake{}, Home: base,
		Targets: []string{filepath.Join(repo, "a.md"), filepath.Join(repo, "b.md")},
		Bin:     filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{}}
	plan, err := a.Plan(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready() != 3 {
		t.Fatalf("routes = %+v", plan.Routes)
	}
	a.Runner = runnerFunc(func(string) (string, error) {
		wt := plan.Worktrees[0]
		return textBlock(filepath.Join(wt, "a.md"), "- one\n- Branch before committing.\n- Rebase onto the default branch.\n") +
			textBlock(filepath.Join(wt, "b.md"), "- two\n- Quote every glob in zsh.\n") +
			"Applied[add]: Branch first -- " + filepath.Join(wt, "a.md") + "\n" +
			"Applied[add]: Quote globs -- " + filepath.Join(wt, "b.md") + "\n" +
			"Applied[add]: Rebase, never merge -- " + filepath.Join(wt, "a.md") + "\n", nil
	})
	res, err := a.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 1 {
		t.Fatalf("changes = %+v", res.Changes)
	}
	c := res.Changes[0].Commits
	files := func(commit string) string {
		return strings.TrimSpace(gitIn(t, repo, "show", "--name-only", "--format=", commit))
	}
	if c["p-01"] == "" || c["p-01"] == c["p-02"] {
		t.Fatalf("commits = %v, want one for a.md and one for b.md", c)
	}
	if c["p-03"] != c["p-01"] {
		t.Errorf("the third proposal's rule is in the commit for %s, but its review names the commit for %s", files(c["p-01"]), files(c["p-03"]))
	}
}

// The last proposal's commit also sweeps up what no outcome named. A last
// proposal whose own file an earlier commit carried still shares that
// commit.
func TestSharedCommitIsNotTheSweep(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "ctx", map[string]string{"a.md": "- one\n", "b.md": "- two\n"})
	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### add: Branch first\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Branch before committing.\n\n"+
		"### add: Quote globs\n- target: "+filepath.Join(repo, "b.md")+"\n- rule: Quote every glob in zsh.\n\n"+
		"### add: Rebase, never merge\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Rebase onto the default branch.\n")
	a := &Applier{Layout: testLayout, Publisher: &review.Fake{}, Home: base,
		Targets: []string{filepath.Join(repo, "a.md"), filepath.Join(repo, "b.md")},
		Bin:     filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{}}
	plan, err := a.Plan(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready() != 3 {
		t.Fatalf("routes = %+v", plan.Routes)
	}
	a.Runner = runnerFunc(func(string) (string, error) {
		wt := plan.Worktrees[0]
		// b.md changes, and its proposal is reported skipped.
		return textBlock(filepath.Join(wt, "a.md"), "- one\n- Branch before committing.\n- Rebase onto the default branch.\n") +
			textBlock(filepath.Join(wt, "b.md"), "- two\n- Quote every glob in zsh.\n") +
			"Applied[add]: Branch first -- " + filepath.Join(wt, "a.md") + "\n" +
			"Skipped[add]: Quote globs -- it repeats a rule\n" +
			"Applied[add]: Rebase, never merge -- " + filepath.Join(wt, "a.md") + "\n", nil
	})
	res, err := a.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 1 {
		t.Fatalf("changes = %+v", res.Changes)
	}
	c := res.Changes[0].Commits
	files := func(commit string) string {
		return strings.TrimSpace(gitIn(t, repo, "show", "--name-only", "--format=", commit))
	}
	if c["p-01"] == "" || files(c["p-01"]) != "a.md" {
		t.Fatalf("commits = %v, want a.md in the first proposal's", c)
	}
	if c["p-03"] != c["p-01"] {
		t.Errorf("the last proposal's rule is in the commit for %s, but its review names the commit for %s", files(c["p-01"]), files(c["p-03"]))
	}
}
