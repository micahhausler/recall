package learn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/review"
)

const twoRepoProposals = `## Proposals

### add: Branch first
- target: ~/dotfiles/.claude/CLAUDE.md
- rule: Branch before committing.
- evidence: s1, s2

### skill: Timed practice
- target: ~/kit/skills/practice/SKILL.md
- name: practice
- rule: steps
- evidence: s3
`

// One repo whose origin can't be fetched: the other repo's proposal still
// goes to review, and the one that couldn't is named.
func TestOneUnreachableRepo(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, twoRepoProposals)
	gitIn(t, f.kit, "remote", "set-url", "origin", filepath.Join(f.home, "gone.git"))
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	t.Logf("run: %v", err)
	if err == nil || !strings.Contains(err.Error(), f.kit) {
		t.Errorf("run: %v, want an error naming %s", err, f.kit)
	}
	if len(f.pub.Changes) != 1 {
		t.Fatalf("published %d change(s), want the dotfiles one", len(f.pub.Changes))
	}
	if res == nil || len(res.Changes) != 1 || res.Changes[0].Repo != f.dot {
		t.Fatalf("result = %+v", res)
	}
	held := false
	for _, o := range res.Outcomes {
		if o.Title == "Timed practice" && !o.Applied && strings.Contains(o.Detail, f.kit) {
			held = true
		}
	}
	if !held {
		t.Errorf("outcomes = %+v, want the kit proposal held back, naming %s", res.Outcomes, f.kit)
	}
	if out := gitIn(t, f.dot, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Errorf("worktrees left behind:\n%s", out)
	}
}

// A repo with no commit yet has nothing to branch from: its proposal is
// held back, and the other repo's still goes to review.
func TestRepoWithNoCommits(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, `## Proposals

### add: Branch first
- target: ~/dotfiles/.claude/CLAUDE.md
- rule: Branch before committing.
- evidence: s1, s2

### skill: Timed practice
- name: practice
- rule: steps
- evidence: s3
`)
	fresh := filepath.Join(f.home, "fresh")
	gitIn(t, f.home, "init", "-q", "-b", "main", fresh)
	f.applier.Skills = filepath.Join(fresh, "skills")
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range plan.Routes {
		t.Logf("route %s %q skip=%q", r.Kind, r.Title, r.Skip)
	}
	res, err := f.applier.Run(ctx, plan)
	if err == nil || !strings.Contains(err.Error(), fresh) {
		t.Errorf("run: %v, want an error naming %s", err, fresh)
	}
	if len(f.pub.Changes) != 1 || res == nil || len(res.Changes) != 1 || res.Changes[0].Repo != f.dot {
		t.Errorf("published %d change(s), result %+v; want the dotfiles change", len(f.pub.Changes), res)
	}
}

// uncovered is a publisher whose credentials don't cover one repo.
type uncovered struct {
	*review.Fake
	repo string
}

func (u uncovered) Committer(ctx context.Context, w *review.Worktree) (string, string, error) {
	if w.Repo == u.repo {
		return "", "", errors.New("the app isn't installed")
	}
	return "", "", nil
}

// Credentials that don't cover one repo hold back that repo's proposals,
// and leave no worktree or branch in it.
func TestOneRepoWithoutCredentials(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, twoRepoProposals)
	f.applier.Publisher = uncovered{Fake: f.pub, repo: f.kit}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	if err == nil || !strings.Contains(err.Error(), f.kit) {
		t.Errorf("run: %v, want an error naming %s", err, f.kit)
	}
	if len(f.pub.Changes) != 1 || res == nil || len(res.Changes) != 1 || res.Changes[0].Repo != f.dot {
		t.Fatalf("published %d change(s), result %+v; want the dotfiles change", len(f.pub.Changes), res)
	}
	if out := gitIn(t, f.kit, "branch", "--list", plan.Branch); out != "" {
		t.Errorf("branch left in the repo that was held back: %s", out)
	}
	if out := gitIn(t, f.kit, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Errorf("worktree left in the repo that was held back:\n%s", out)
	}
}

// expired is a publisher whose credentials answer for one repo as the
// run's deadline passes.
type expired struct {
	*review.Fake
	repo   string
	cancel context.CancelFunc
}

func (e expired) Committer(ctx context.Context, w *review.Worktree) (string, string, error) {
	if w.Repo == e.repo {
		e.cancel() // as a passed deadline does
		return "", "", ctx.Err()
	}
	return "", "", nil
}

// Credentials that fail as the run's deadline passes leave no worktree or
// branch in the repo they were asked about, whichever repo that is.
func TestCredentialsEndWithTheDeadline(t *testing.T) {
	for _, which := range []string{"first repo", "second repo"} {
		t.Run(which, func(t *testing.T) {
			f := newApplyFixture(t, twoRepoProposals)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo := f.dot
			if which == "second repo" {
				repo = f.kit
			}
			f.applier.Publisher = expired{Fake: f.pub, repo: repo, cancel: cancel}
			plan, err := f.applier.Plan(ctx, f.run)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.applier.Run(ctx, plan); err == nil {
				t.Fatal("run succeeded")
			}
			for i, repo := range plan.Repos {
				if out := gitIn(t, repo, "branch", "--list", plan.Branch); out != "" {
					t.Errorf("%s: branch kept: %s", filepath.Base(repo), out)
				}
				if _, err := os.Stat(plan.Worktrees[i]); !os.IsNotExist(err) {
					t.Errorf("%s: worktree kept", filepath.Base(repo))
				}
			}
		})
	}
}
