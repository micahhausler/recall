package learn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/review"
)

// separateGitDir moves repo's .git beside it, the way a dotfiles repo at ~
// keeps none in its work tree.
func separateGitDir(t *testing.T, repo string) review.GitDirs {
	t.Helper()
	dir := repo + "-git"
	if err := os.Rename(filepath.Join(repo, ".git"), dir); err != nil {
		t.Fatal(err)
	}
	return review.NewGitDirs(review.GitDir{WorkTree: repo, Dir: dir})
}

// One apply stages a change in a checkout with a separate git dir and one
// in an ordinary repo nested under it, and the next refresh reads both.
func TestApplySeparateGitDir(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, `## Proposals

### add: Branch first
- target: ~/dotfiles/.claude/CLAUDE.md
- rule: Branch before committing.

### skill: Timed practice
- name: practice
- rule: steps

### add: Kept out of the repo
- target: ~/dotfiles/private.md
- rule: Mine alone.
`)
	private := filepath.Join(f.dot, "private.md")
	writeFile(t, private, "- mine alone\n")
	f.applier.Targets = append(f.applier.Targets, private)
	nested := filepath.Join(f.dot, "src", "kit")
	if err := os.MkdirAll(filepath.Dir(nested), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.kit, nested); err != nil {
		t.Fatal(err)
	}
	dirs := separateGitDir(t, f.dot)
	a := f.applier
	a.Skills, a.Bin, a.Git, a.Publisher = filepath.Join(nested, "skills"), filepath.Join(nested, "bin"), dirs, review.Branch{Git: dirs}

	plan, err := a.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan.Repos, ","); plan.Ready() != 2 || got != f.dot+","+nested {
		t.Fatalf("%d ready in %s: %+v", plan.Ready(), got, plan.Routes)
	}
	if got := plan.Routes[2].Untracked; got != private {
		t.Errorf("an untracked file in the listed tree: untracked = %q, want it held", got)
	}
	res, err := a.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 2 || res.Changes[0].Repo != f.dot || res.Changes[1].Repo != nested {
		t.Fatalf("changes = %+v", res.Changes)
	}
	gitDir := func(args ...string) string {
		return gitIn(t, f.dot, append([]string{"--git-dir", dirs[0].Dir, "--work-tree", f.dot}, args...)...)
	}
	if got := gitDir("show", "--name-only", "--format=", res.Changes[0].Commit); got != ".claude/CLAUDE.md" {
		t.Errorf("the dotfiles commit touches %q", got)
	}
	if got := gitIn(t, nested, "show", "--name-only", "--format=", plan.Branch); got != "skills/practice/SKILL.md" {
		t.Errorf("the nested repo's commit touches %q", got)
	}
	if live, _ := os.ReadFile(filepath.Join(f.dot, ".claude", "CLAUDE.md")); string(live) != "# Rules\n\n- one\n" {
		t.Errorf("live file changed: %q", live)
	}
	if _, err := os.Lstat(filepath.Join(f.dot, ".git")); !os.IsNotExist(err) {
		t.Error("a .git appeared in the work tree")
	}

	l := &Ledger{}
	if n := l.RecordReviews(plan, res, "branch"); n != 2 {
		t.Fatalf("recorded %d reviews", n)
	}
	refresh := func(g review.GitDirs) (int, error) {
		return l.RefreshReviews(ctx, g, func(string) (review.Publisher, error) { return review.Branch{Git: g}, nil },
			time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC))
	}
	if n, err := refresh(dirs); n != 0 || err != nil {
		t.Errorf("an unmerged change was decided: %d, %v", n, err)
	}
	// With the mapping gone, its review stays pending and the other repo's
	// is still read.
	gitIn(t, nested, "merge", "-q", plan.Branch)
	if n, err := refresh(nil); n != 1 || err == nil || !strings.Contains(err.Error(), f.dot+": can't read") {
		t.Errorf("unmapped refresh decided %d, %v", n, err)
	}
	if l.Reviews[0].Verdict != review.Pending || l.Reviews[1].Verdict != review.Merged {
		t.Errorf("verdicts = %s, %s; want pending, merged", l.Reviews[0].Verdict, l.Reviews[1].Verdict)
	}
	gitDir("merge", "-q", "--no-edit", plan.Branch)
	if n, err := refresh(dirs); n != 1 || err != nil || l.Reviews[0].Verdict == review.Pending {
		t.Errorf("merged refresh decided %d, %v: %+v", n, err, l.Reviews[0])
	}
}

// One unreadable repo is one line, however many of its proposals wait.
func TestRefreshReviewsSaysEachCauseOnce(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	l := &Ledger{}
	for _, c := range []string{"a1", "b2", "c3"} {
		l.Reviews = append(l.Reviews, Review{Title: c, Via: "branch", Repo: gone, Branch: "learn-x", Base: "main", Commit: c, Verdict: review.Pending})
	}
	n, err := l.RefreshReviews(context.Background(), nil, func(string) (review.Publisher, error) { return review.Branch{}, nil }, time.Now())
	if n != 0 || err == nil || strings.Count(err.Error(), "can't read") != 1 {
		t.Errorf("decided %d, err %v; want one cause", n, err)
	}
}

func TestDiscoverAndLocateSeparateGitDir(t *testing.T) {
	isolateGit(t)
	home := review.Resolve(t.TempDir())
	repo := liveRepo(t, home, "notes", map[string]string{"CLAUDE.md": "# Rules\n", "pkg/CLAUDE.md": "# Pkg\n"})
	gitIn(t, repo, "remote", "set-url", "origin", "git@example.com:you/notes.git")
	dirs := separateGitDir(t, repo)
	writeFile(t, filepath.Join(repo, "loose", "CLAUDE.md"), "# Untracked\n")

	got, err := DiscoverRepo(context.Background(), dirs, repo, testLayout)
	if err != nil {
		t.Fatal(err)
	}
	if paths := strings.Join(got.Paths(), ","); got.Remote != "example.com/you/notes" ||
		paths != filepath.Join(repo, "CLAUDE.md")+","+filepath.Join(repo, "pkg", "CLAUDE.md") {
		t.Errorf("remote %q, files %s", got.Remote, paths)
	}

	if root, remote := LocateCheckout(home, dirs)(filepath.Join(repo, "pkg")); root != repo || remote != "example.com/you/notes" {
		t.Errorf("located %q, %q", root, remote)
	}
	// A listed tree at home claims no session, like a ~/.git.
	if root, remote := LocateCheckout(repo, dirs)(filepath.Join(repo, "pkg")); root != "" || remote != "" {
		t.Errorf("a home repo claimed a session: %q, %q", root, remote)
	}
}
