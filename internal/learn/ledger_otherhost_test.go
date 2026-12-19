package learn

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
)

// Another machine's forced run left a review branch in its checkout. The
// proposing machine keeps the same repo at the same path, without that
// branch, and the owner hasn't decided anything.
func TestOtherHostsBranchReviewStaysPending(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "dotfiles", map[string]string{"CLAUDE.md": "# Rules\n\n- one\n"})
	const rule = "Prefer table tests over copies."

	// laptop-b: the review branch, one commit, never pushed.
	gitIn(t, repo, "checkout", "-q", "-b", "learn-laptop-b-2026-11-04")
	writeFile(t, filepath.Join(repo, "CLAUDE.md"), "# Rules\n\n- one\n- "+rule+"\n")
	gitIn(t, repo, "commit", "-q", "-am", "add: Prefer table tests")
	commit := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "checkout", "-q", "main")
	pending := Review{Kind: "add", Title: "Prefer table tests", Rule: rule, RuleHash: ruleHash(rule),
		Via: "branch", Where: "branch learn-laptop-b-2026-11-04", Repo: repo,
		Branch: "learn-laptop-b-2026-11-04", Base: "origin/main", Commit: commit,
		Verdict: review.Pending, Proposed: "2026-11-04"}
	st := store.NewMem()
	if _, err := PutHostReviews(ctx, st, "laptop-b", &Ledger{Reviews: []Review{pending}}, time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	// laptop-a: its own clone of the same repo, at the same path.
	if err := os.Rename(repo, repo+"-on-laptop-b"); err != nil {
		t.Fatal(err)
	}
	gitIn(t, base, "clone", "-q", filepath.Join(base, "dotfiles.git"), repo)
	l, err := SyncLedger(ctx, st, filepath.Join(t.TempDir(), "ledger.json"), "laptop-a", "laptop-a", true, io.Discard)
	if err != nil || len(l.Reviews) != 1 {
		t.Fatalf("the proposing machine folded %d review(s), %v; want 1", len(l.Reviews), err)
	}
	_, err = l.RefreshReviews(ctx, nil, func(string) (review.Publisher, error) { return review.Branch{}, nil },
		time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC))
	if got := l.Reviews[0].Verdict; got != review.Pending {
		t.Errorf("verdict = %s (%v), want pending: the branch waits on laptop-b", got, err)
	}
}
