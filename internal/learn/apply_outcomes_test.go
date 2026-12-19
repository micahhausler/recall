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

// twoTargets is a repo with two target files and an add for each.
func twoTargets(t *testing.T) (a *Applier, repo, run string) {
	t.Helper()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo = liveRepo(t, base, "ctx", map[string]string{"a.md": "- one\n", "b.md": "- two\n"})
	run = filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### add: Branch first\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Branch before committing.\n\n"+
		"### add: Quote globs\n- target: "+filepath.Join(repo, "b.md")+"\n- rule: Quote every glob in zsh.\n")
	a = &Applier{Layout: testLayout, Publisher: &review.Fake{}, Home: base,
		Targets: []string{filepath.Join(repo, "a.md"), filepath.Join(repo, "b.md")},
		Bin:     filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{}}
	return a, repo, run
}

// A proposal whose returned file was refused gets no review, however its
// outcome line names the file.
func TestTextModeRefusedFileIsNotRecordedAsAReview(t *testing.T) {
	for name, paths := range map[string]func(wt string) string{
		"no paths":       func(string) string { return "" },
		"relative path":  func(string) string { return " -- b.md" },
		"trailing note":  func(wt string) string { return " -- " + filepath.Join(wt, "b.md") + "; updated" },
		"the exact path": func(wt string) string { return " -- " + filepath.Join(wt, "b.md") },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			a, repo, run := twoTargets(t)
			plan, err := a.Plan(ctx, run)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Ready() != 2 {
				t.Fatalf("routes = %+v", plan.Routes)
			}
			a.Runner = runnerFunc(func(string) (string, error) {
				wt := plan.Worktrees[0]
				return textBlock(filepath.Join(wt, "a.md"), "- one\n- Branch before committing.\n") +
					textBlock(filepath.Join(wt, "b.md"), "- two\n- Quote every glob in zsh.\n") +
					textBlock(filepath.Join(wt, "b.md"), "- two\n- Quote every glob in zsh, again.\n") + // twice: refused
					"Applied[add]: Branch first -- " + filepath.Join(wt, "a.md") + "\n" +
					"Applied[add]: Quote globs" + paths(wt) + "\n", nil
			})
			res, err := a.Run(ctx, plan)
			if err != nil {
				t.Fatal(err)
			}
			if got := gitIn(t, repo, "show", plan.Branch+":b.md"); got != "- two" {
				t.Fatalf("b.md on the branch = %q, want it untouched", got)
			}
			for _, o := range res.Outcomes {
				if o.Title == "Quote globs" && o.Applied {
					t.Errorf("the refused proposal reads as applied: %+v", o)
				}
			}
			l := &Ledger{}
			l.RecordReviews(plan, res, "branch")
			for _, rv := range l.Reviews {
				if rv.Title == "Quote globs" {
					t.Errorf("a review was recorded for the refused proposal: %+v", rv)
				}
			}
		})
	}
}

// A proposal that landed gets its review by its route when its outcome
// line names no path.
func TestPathlessOutcomeStillRecordsAReview(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, "## Proposals\n\n"+
		"### add: Branch first\n- target: ~/dotfiles/.claude/CLAUDE.md\n- rule: Branch before committing.\n- evidence: s1, s2\n\n"+
		"### skill: Timed practice\n- name: practice\n- rule: steps\n- evidence: s3\n")
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		var edits []string
		for _, line := range strings.Split(input, "\n") {
			if p, ok := strings.CutPrefix(line, "- edit: "); ok {
				writeFile(t, p, "edited\n")
				edits = append(edits, p)
			}
		}
		if len(edits) != 2 {
			t.Fatalf("edits = %v", edits)
		}
		return "Applied[add]: Branch first -- " + edits[0] + "\nApplied[skill]: Timed practice\n", nil
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 2 {
		t.Fatalf("changes = %+v", res.Changes)
	}
	if got := gitIn(t, f.kit, "show", plan.Branch+":skills/practice/SKILL.md"); got != "edited" {
		t.Fatalf("the skill didn't land: %q", got)
	}
	l := &Ledger{}
	l.RecordReviews(plan, res, "branch")
	found := false
	for _, rv := range l.Reviews {
		if rv.Title == "Timed practice" {
			found = true
			if rv.Repo != f.kit {
				t.Errorf("review recorded in %s, want %s", rv.Repo, f.kit)
			}
		}
	}
	if !found {
		t.Errorf("no review recorded for a proposal that landed; reviews = %+v, changes = %+v", l.Reviews, res.Changes)
	}
}

// A proposal reported applied in a repo that didn't change stays out of
// the review of the repo that did.
func TestUnchangedReposProposalStaysOutOfAnotherReposReview(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, "## Proposals\n\n"+
		"### add: Branch first\n- target: ~/dotfiles/.claude/CLAUDE.md\n- rule: Branch before committing.\n- evidence: s1, s2\n\n"+
		"### skill: Timed practice\n- name: practice\n- rule: steps\n- evidence: s3\n")
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		var edits []string
		for _, line := range strings.Split(input, "\n") {
			if p, ok := strings.CutPrefix(line, "- edit: "); ok {
				edits = append(edits, p)
			}
		}
		if len(edits) != 2 {
			t.Fatalf("edits = %v", edits)
		}
		writeFile(t, edits[1], "steps\n") // only the skill
		return "Applied[add]: Branch first -- " + edits[0] + "\nApplied[skill]: Timed practice -- " + edits[1] + "\n", nil
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 1 || res.Changes[0].Repo != f.kit {
		t.Fatalf("changes = %+v", res.Changes)
	}
	// The kit is public (keep.public); the dotfiles repo isn't.
	if body := f.pub.Changes[0].Body; strings.Contains(body, "Branch first") {
		t.Errorf("the kit's review names the dotfiles repo's proposal:\n%s", body)
	}
	for _, o := range res.Outcomes {
		if o.Title == "Branch first" && o.Applied {
			t.Errorf("a proposal whose file didn't change reads as applied: %+v", o)
		}
	}
	l := &Ledger{}
	l.RecordReviews(plan, res, "branch")
	for _, rv := range l.Reviews {
		if rv.Title == "Branch first" {
			t.Errorf("a review in %s was recorded for a proposal that changed nothing: %+v", rv.Repo, rv)
		}
	}
}

// An edit to a file no proposal was routed to leaves nothing to review.
func TestUnroutedEditPublishesNothing(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, branchFirst)
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		wrong := filepath.Join(dirs[0], "CLAUDE.md") // routed: .claude/CLAUDE.md
		writeFile(t, wrong, "- Branch before committing.\n")
		return "Applied[add]: Branch first -- " + wrong + "\n", nil
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.pub.Changes) != 0 {
		head := gitIn(t, f.dot, "rev-parse", plan.Branch)
		base := gitIn(t, f.dot, "rev-parse", "origin/main")
		t.Errorf("published a change with proposals %v; its branch adds a commit: %v", f.pub.Changes[0].Proposals, head != base)
	}
	if out := gitIn(t, f.dot, "branch", "--list", plan.Branch); len(f.pub.Changes) == 0 && out != "" {
		t.Errorf("branch kept with nothing to review: %s", out)
	}
	for _, o := range res.Outcomes {
		if o.Applied {
			t.Errorf("a proposal whose file didn't change reads as applied: %+v", o)
		}
	}
	l := &Ledger{}
	l.RecordReviews(plan, res, "branch")
	if len(l.Reviews) != 0 {
		t.Errorf("a review was recorded with no commit of its own: %+v", l.Reviews)
		// The base's own commit is always in the base.
		if _, err := l.RefreshReviews(ctx, nil, func(string) (review.Publisher, error) { return review.Branch{}, nil },
			time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if v := l.Reviews[0].Verdict; v != review.Pending {
			t.Errorf("the next refresh decided it %s, and the base holds %q", v, gitIn(t, f.dot, "show", "origin/main:.claude/CLAUDE.md"))
		}
	}
}
