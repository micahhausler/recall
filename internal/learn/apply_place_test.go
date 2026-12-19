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

// A proposal reported applied on a file routed to another proposal, with
// its own file unchanged, reads as not applied and gets no review.
func TestAProposalNamedOnAnotherProposalsFileIsNotApplied(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "ctx", map[string]string{"a.md": "- one\n", "b.md": "- two\n"})
	other := liveRepo(t, base, "other", map[string]string{"c.md": "- three\n"})
	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### add: Branch first\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Branch before committing.\n\n"+
		"### add: Quote globs\n- target: "+filepath.Join(repo, "b.md")+"\n- rule: Quote every glob in zsh.\n\n"+
		"### add: Count the cats\n- target: "+filepath.Join(other, "c.md")+"\n- rule: Count every cat twice.\n")
	a := &Applier{Layout: testLayout, Publisher: &review.Fake{}, Home: base,
		Targets: []string{filepath.Join(repo, "a.md"), filepath.Join(repo, "b.md"), filepath.Join(other, "c.md")},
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
		at := filepath.Join(plan.Worktrees[0], "a.md")
		return textBlock(at, "- one\n- Branch before committing.\n") +
			"Applied[add]: Branch first -- " + at + "\n" +
			"Applied[add]: Quote globs -- " + at + "\n" +
			"Applied[add]: Count the cats -- " + at + "\n", nil
	})
	res, err := a.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Outcomes {
		if o.Applied != (o.Route == "p-01") {
			t.Errorf("%s: applied = %v (%s)", o.Title, o.Applied, o.Detail)
		}
	}
	if len(res.Changes) != 1 {
		t.Fatalf("changes = %+v", res.Changes)
	}
	if got := res.Changes[0].Commits; len(got) != 1 || got["p-01"] == "" {
		t.Errorf("commits = %v, want one for p-01 alone", got)
	}
	l := &Ledger{}
	l.RecordReviews(plan, res, "branch")
	if len(l.Reviews) != 1 || l.Reviews[0].Title != "Branch first" {
		t.Errorf("reviews = %+v, want Branch first alone", l.Reviews)
	}
}

// A hook graduate whose outcome line names no path is reviewed in the repo
// its script landed in, as well as the one whose settings the binary edited.
func TestAPathlessHookGraduateIsReviewedWhereItsScriptLanded(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, "## Proposals\n\n"+
		"### graduate: Block force pushes\n- target: ~/kit/bin/no-force-push\n- replaces: r-0008\n- enforce: hook\n- hook: PreToolUse Bash\n- rule: a script sketch\n- evidence: r-0008\n")
	settings := filepath.Join(f.dot, ".claude", "settings.json")
	writeFile(t, settings, "{\n  \"model\": \"opus\"\n}\n")
	writeFile(t, filepath.Join(f.dot, ".claude", "CLAUDE.md"), "# Rules\n\n- one\n- Never force-push.\n")
	gitIn(t, f.dot, "add", "-A")
	gitIn(t, f.dot, "commit", "-q", "-m", "settings")
	gitIn(t, f.dot, "push", "-q", "origin", "HEAD:main")
	f.applier.Settings = settings
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready() != 1 || len(plan.Repos) != 2 {
		t.Fatalf("plan: %+v in %v", plan.Routes, plan.Repos)
	}
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		for _, line := range strings.Split(input, "\n") {
			if p, ok := strings.CutPrefix(line, "- script: "); ok {
				writeFile(t, p, "#!/bin/sh\nexit 2\n")
			}
			if _, at, ok := strings.Cut(line, ": edit at "); ok && strings.HasSuffix(at, "CLAUDE.md") {
				writeFile(t, at, "# Rules\n\n- one\n")
			}
		}
		return "Applied[graduate]: Block force pushes", nil
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 2 {
		t.Fatalf("changes = %+v", res.Changes)
	}
	for _, c := range res.Changes {
		if c.Commits["p-01"] == "" {
			t.Errorf("%s: no commit recorded for the graduate: proposals %v", filepath.Base(c.Repo), c.Proposals)
		}
	}
	l := &Ledger{}
	l.RecordReviews(plan, res, "branch")
	if len(l.Reviews) != 2 {
		t.Errorf("reviews = %+v, want one in each repo", l.Reviews)
	}
}
