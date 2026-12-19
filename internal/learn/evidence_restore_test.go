package learn

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/evidence"
	"github.com/micahhausler/recall/internal/store"
)

// A pull request whose evidence goes back to what an earlier pass stored:
// a check fails, passes, and fails again. The window holds what the pull
// request shows now.
func TestEvidenceReturnsToAnEarlierState(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	const repo = "example.com/you/example"
	comment := evidence.Item{Source: evidence.SourceReview, Repo: repo, PR: repo + "#4", Author: "reviewer",
		Text: "this re-reads the file on every call", When: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	failed := evidence.Item{Source: evidence.SourceCI, Repo: repo, PR: repo + "#4",
		Text: "check test failed", When: time.Date(2026, 11, 9, 13, 0, 0, 0, time.UTC)}
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	for i, pass := range []struct {
		items []evidence.Item
		now   time.Time
	}{
		{[]evidence.Item{comment, failed}, day(10)},
		{[]evidence.Item{comment}, day(11)},
		{[]evidence.Item{comment, failed}, day(12)},
	} {
		if _, err := PutEvidence(ctx, st, pass.items, "github", pass.now); err != nil {
			t.Fatalf("pass %d: %v", i+1, err)
		}
	}
	obs, err := ListObservations(ctx, st, EvidenceHarness("github"))
	if err != nil || len(obs) != 1 {
		t.Fatalf("observations = %+v, %v", obs, err)
	}
	var texts []string
	for _, o := range obs[0].Observations {
		texts = append(texts, o.Text)
	}
	if !strings.Contains(strings.Join(texts, "\n"), "check test failed") {
		t.Errorf("the window holds %q, observed %s; the pull request shows the failed check again", texts, obs[0].ObservedAt)
	}
	// Unchanged since: nothing more is stored.
	before, _ := st.List(ctx, "analysis/")
	if n, err := PutEvidence(ctx, st, []evidence.Item{comment, failed}, "github", day(13)); err != nil || n != 0 {
		t.Errorf("an unchanged pull request stored %d record(s), %v", n, err)
	}
	if after, _ := st.List(ctx, "analysis/"); len(after) != len(before) {
		t.Errorf("keys went from %d to %d on an unchanged pass", len(before), len(after))
	}
}
