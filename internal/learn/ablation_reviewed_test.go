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

// A rule whose retire is in review, or was rejected, isn't replayed again.
func TestAblationSkipsRulesAlreadyInReview(t *testing.T) {
	for _, verdict := range []review.Verdict{review.Pending, review.Closed} {
		base := review.Resolve(t.TempDir())
		target := filepath.Join(base, "CLAUDE.md")
		writeFile(t, target, "- "+outgrownRule+"\n")
		ledger, window := outgrownLedger(target)
		ledger.Reviews = []Review{{
			Proposed: "2026-11-04", Kind: "retire", Title: ablationTitle(ledger.Rules[0]), Replaces: "r-0001",
			Rule: outgrownRule, RuleHash: ruleHash(outgrownRule), Verdict: verdict, Decided: "2026-11-05",
		}}
		fake := &model.Fake{Responses: []string{
			"## Proposals\n\n(none)\n",
			"Next: write the assignment quoted\nVerdict: avoids",
		}}
		r := &Reducer{Runner: fake, Model: "opus", Ledger: ledger, Home: base, Targets: []string{target},
			Clock:  &clock.Fake{T: time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)},
			Replay: &Replayer{Runner: fake, Model: "sonnet", Load: loadOutgrownSession}}
		dir := filepath.Join(base, "state", "2026-11-11")
		if _, _, err := r.Run(context.Background(), window, dir); err != nil {
			t.Fatal(err)
		}
		if len(fake.Calls) != 1 {
			t.Errorf("review %s: model calls = %d, want the reduce alone", verdict, len(fake.Calls))
		}
	}
}
