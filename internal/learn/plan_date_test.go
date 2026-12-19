package learn

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
)

// A day's second run, applied on a later day, records its reviews under
// the run's own date, the one its propose cited its candidates under.
func TestSuffixedRunKeepsItsDateWhenAppliedLater(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, "")
	run := filepath.Join(f.home, "state", "2026-11-11-2")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n### add: Branch first\n- target: ~/dotfiles/.claude/CLAUDE.md\n"+
		"- rule: Branch before committing.\n- evidence: c-0001\n")
	f.applier.Clock = &clock.Fake{T: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)} // the next morning
	plan, err := f.applier.Plan(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Date != "2026-11-11" {
		t.Errorf("plan date = %s, want the run's own, 2026-11-11", plan.Date)
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	l := &Ledger{}
	if n := l.RecordReviews(plan, res, "branch"); n != 1 {
		t.Fatalf("recorded %d reviews, want 1", n)
	}
	// What the propose recorded on the day it ran.
	clusters := []Cluster{{ID: "c-0001", Proposed: []Cited{{Date: "2026-11-11", Kind: "add", Title: "Branch first"}}}}
	if open, used := Open(clusters, l.Reviews); used != 1 || len(open) != 0 {
		t.Errorf("the candidate behind a pending review is open again: open = %+v, review proposed %s", open, l.Reviews[0].Proposed)
	}
}
