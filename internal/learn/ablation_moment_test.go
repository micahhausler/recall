package learn

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
)

// A source session whose only owner-typed observation is another lesson
// gives the ablation no moment to replay.
func TestAblationSkipsUnrelatedMoment(t *testing.T) {
	base := review.Resolve(t.TempDir())
	target := filepath.Join(base, "CLAUDE.md")
	writeFile(t, target, "- "+outgrownRule+"\n- Use tabs, not spaces, in config files.\n")
	ledger := &Ledger{Rules: []Rule{{
		ID: "r-0001", Target: target, Text: outgrownRule, TextHash: textHash(outgrownRule),
		Created: "2026-05-01", LastRelevant: "2026-11-01",
		Models: []string{"claude-old-1"}, SourceSessions: []string{"s1"},
	}}}
	s1 := session("s1", "2026-10-01", "Config files are formatted with tabs.")
	s1.Models = []string{"claude-old-1"}
	s1.Observations[0].Quote, s1.Observations[0].Source = "use tabs not spaces", SourceOwner
	s2 := session("s2", "2026-11-10", "Pull request descriptions stay short and high level.")
	s2.Models = []string{"claude-new-1"}
	if sim := similarity(outgrownRule, s1.Observations[0].Text); sim != 0 {
		t.Fatalf("fixture: similarity = %v, want 0", sim)
	}
	load := func(harness, id string) ([]events.Event, bool) {
		if id != "s1" {
			return nil, false
		}
		return replaySession(), true
	}
	fake := &model.Fake{Responses: []string{
		"## Proposals\n\n(none)\n",
		"Next: reformat with tabs\nVerdict: avoids",
	}}
	r := &Reducer{Runner: fake, Model: "opus", Ledger: ledger, Home: base, Targets: []string{target},
		Clock:  &clock.Fake{T: time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)},
		Replay: &Replayer{Runner: fake, Model: "sonnet", Load: load}}
	dir := filepath.Join(base, "state", "2026-11-11")
	if _, _, err := r.Run(context.Background(), []SessionObservations{s1, s2}, dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "proposals.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ParseProposals(string(data)) {
		if p.Kind == "retire" {
			t.Errorf("retire proposed for %s on a replay of another lesson's mistake: %s", p.Replaces, p.Title)
		}
	}
	if len(fake.Calls) != 1 {
		t.Errorf("model calls = %d, want the reduce alone", len(fake.Calls))
	}
}
