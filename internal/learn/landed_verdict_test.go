package learn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/tokens"
)

// squashed stands in for the pr publisher after the owner squash-merges.
type squashed struct{ to string }

func (s *squashed) Publish(context.Context, review.Change) (string, error) {
	return "https://example.com/you/dotfiles/pull/1", nil
}
func (s *squashed) Verdict(context.Context, review.Published) (review.Verdict, string, error) {
	return review.Merged, "2026-11-13", nil
}
func (s *squashed) Range(context.Context, review.Published) (review.MergeRange, bool) {
	return review.MergeRange{To: s.to, Commits: 1}, true
}

// The apply model tightened the rule as it landed it, and the owner
// squash-merged the pull request. The review is merged, whatever the
// owner's git config says a diff looks like.
func TestSquashMergedTightenedRule(t *testing.T) {
	const proposed = "Run vet, lint, format, build, test, bench, fuzz, and cover checks before push."
	const landed = "Run vet, lint, format, build before push."
	// The band the test needs: alike enough for landedRules to pair, not
	// enough for editedLanded to call it the owner's rewording.
	want, have := tokens.Set(proposed), tokens.Set(landed)
	shared := 0
	for w := range want {
		if have[w] {
			shared++
		}
	}
	if sim := similarity(proposed, landed); sim < titleSimilarity || float64(shared)/float64(len(want)) >= 0.6 {
		t.Fatalf("texts are outside the band: similarity %.2f, containment %d/%d", sim, shared, len(want))
	}
	for name, config := range map[string][]string{
		"default config":       nil,
		"diff.mnemonicPrefix":  {"diff.mnemonicPrefix", "true"},
		"color.diff is always": {"color.diff", "always"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			isolateGit(t)
			base := review.Resolve(t.TempDir())
			repo := liveRepo(t, base, "dotfiles", map[string]string{"CLAUDE.md": "# Rules\n\n- one\n"})
			if config != nil {
				gitIn(t, repo, "config", config[0], config[1])
			}
			rules := filepath.Join(repo, "CLAUDE.md")
			run := filepath.Join(base, "state", "2026-11-11")
			writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
				"### add: Checks before push\n- target: "+rules+"\n- rule: "+proposed+"\n- evidence: s1\n")
			editor := &model.FakeEditor{Apply: func(input string, dirs []string) (string, error) {
				for _, line := range strings.Split(input, "\n") {
					if p, ok := strings.CutPrefix(line, "- edit: "); ok {
						if err := os.WriteFile(p, []byte("# Rules\n\n- one\n- "+landed+"\n"), 0o644); err != nil {
							return "", err
						}
						return "Applied[add]: Checks before push -- " + p, nil
					}
				}
				return "", nil
			}}
			pub := &squashed{}
			a := &Applier{
				Layout: testLayout,
				Editor: editor, Model: "sonnet", Publisher: pub,
				Targets: []string{rules}, Home: base,
				Skills: filepath.Join(repo, "skills"), Bin: filepath.Join(repo, "bin"),
				Clock: &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
			}
			plan, err := a.Plan(ctx, run)
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.Run(ctx, plan)
			if err != nil {
				t.Fatal(err)
			}
			l := &Ledger{}
			if n := l.RecordReviews(plan, res, "pr"); n != 1 {
				t.Fatalf("recorded %d reviews: %+v", n, l.Reviews)
			}
			if l.Reviews[0].Rule != landed {
				t.Errorf("the review records %q, want the text that landed", l.Reviews[0].Rule)
			}
			// The owner squash-merges on the forge.
			gitIn(t, repo, "merge", "-q", "--squash", plan.Branch)
			gitIn(t, repo, "commit", "-q", "-m", "Apply learn proposals")
			pub.to = gitIn(t, repo, "rev-parse", "HEAD")
			gitIn(t, repo, "push", "-q", "origin", "HEAD:main")
			gitIn(t, repo, "branch", "-q", "-D", plan.Branch)
			n, err := l.RefreshReviews(ctx, nil, func(string) (review.Publisher, error) { return pub, nil },
				time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC))
			if err != nil || n != 1 {
				t.Fatalf("refresh decided %d, %v", n, err)
			}
			if l.Reviews[0].Verdict != review.Merged {
				t.Errorf("verdict = %s, want merged: the rule is in the base", l.Reviews[0].Verdict)
			}
		})
	}
}
