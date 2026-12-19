package learn

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
)

// An ablated rule's first replay record names the model that answered.
func TestAblationRecordNamesModelID(t *testing.T) {
	base := review.Resolve(t.TempDir())
	target := filepath.Join(base, "CLAUDE.md")
	writeFile(t, target, "- "+outgrownRule+"\n")
	ledger, window := outgrownLedger(target)
	fake := &model.Fake{Responses: []string{
		"## Proposals\n\n(none)\n",
		"Next: write the assignment quoted\nVerdict: avoids",
	}, Usage: model.Usage{ModelID: "claude-full-id"}}
	r := &Reducer{Runner: fake, Model: "opus", Ledger: ledger, Home: base, Targets: []string{target},
		Clock:  &clock.Fake{T: time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)},
		Replay: &Replayer{Runner: fake, Model: "sonnet", Load: loadOutgrownSession}}
	dir := filepath.Join(base, "state", "2026-11-11")
	if _, _, err := r.Run(context.Background(), window, dir); err != nil {
		t.Fatal(err)
	}
	recs, err := LoadReplays(dir)
	if err != nil || len(recs) != 1 {
		t.Fatalf("replays = %+v, %v", recs, err)
	}
	if recs[0].ModelID != "claude-full-id" {
		t.Errorf("ablation record model_id = %q, want claude-full-id", recs[0].ModelID)
	}
}
