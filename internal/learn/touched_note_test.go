package learn

import (
	"testing"

	"github.com/micahhausler/recall/internal/review"
)

// A note rewritten after the owner's verdict is no session since.
func TestTouchedNoteIsNoLaterSession(t *testing.T) {
	lesson := "Shell words that begin with an equals sign must be quoted in zsh."
	s1 := session("s1", "2026-10-01", lesson)
	note := SessionObservations{Harness: "claude", Session: "memory:proj/zsh", LastEvent: "2026-11-09T12:00:00Z",
		Observations: []Observation{{Category: CategoryMemory, Text: lesson, Origin: "s1"}}}
	cl := &CandidateLedger{}
	clusters := cl.Cluster([]SessionObservations{s1, note}, "", "2026-10-02")
	cl.Cite([]Proposal{{Kind: "add", Title: "Quote equals", Candidates: []string{clusters[0].ID}}}, "2026-10-02")
	reviews := []Review{{Kind: "add", Title: "Quote equals", Proposed: "2026-10-02", Verdict: review.Closed, Decided: "2026-10-05"}}

	open, used := Open(cl.Cluster([]SessionObservations{s1, note}, "", "2026-11-11"), reviews)
	if len(open) != 0 || used != 1 {
		t.Errorf("a rejected candidate came back with no session since the verdict: %d open, %d used", len(open), used)
	}

	// A session after the verdict still brings it back.
	s2 := session("s2", "2026-11-10", lesson)
	open, _ = Open(cl.Cluster([]SessionObservations{s1, note, s2}, "", "2026-11-11"), reviews)
	if len(open) != 1 {
		t.Errorf("open = %d, want the candidate back on a later session", len(open))
	}
}
