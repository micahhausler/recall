package learn

import (
	"testing"
	"time"
)

// A violation of a wording the rule has replaced, by a session that ran
// after the reword, doesn't ask for another reword.
func TestViolationOfReplacedWordingDoesNotAgeRule(t *testing.T) {
	oldText, newText := "Ask before pushing.", "Ask before every git push, even to a fork."
	ledger := func() *Ledger {
		return &Ledger{Rules: []Rule{{ID: "r-0001", Target: "/x/CLAUDE.md", Text: newText, TextHash: textHash(newText),
			Created: "2026-06-01", Since: "2026-11-05", LastRelevant: "2026-11-01",
			Supersedes: []Version{{TextHash: textHash(oldText), Text: oldText, Until: "2026-11-05"}}}}}
	}
	hit := func(text string) []SessionHits {
		return []SessionHits{{Harness: "claude", Host: "laptop-b", Session: "s1", LastEvent: "2026-11-08T10:00:00Z",
			Rules: []RuleRef{{ID: "r-0001", TextHash: textHash(text)}},
			Hits:  []RuleHit{{ID: "r-0001", TextHash: textHash(text), Status: "violated"}}}}
	}
	now := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)

	l := ledger()
	l.ApplyHits(nil, hit(oldText))
	if aging := l.Age(now, 90); len(aging.Reword) != 0 {
		t.Errorf("reword asked for on a violation of the replaced wording (last violated %s, since %s)",
			aging.Reword[0].LastViolated, aging.Reword[0].Since)
	}
	if l.Rules[0].LastRelevant != "2026-11-08" {
		t.Errorf("last relevant = %s, want the violation's day: the rule mattered", l.Rules[0].LastRelevant)
	}

	// The wording as it reads now, violated, still asks for one.
	l = ledger()
	l.ApplyHits(nil, hit(newText))
	if aging := l.Age(now, 90); len(aging.Reword) != 1 {
		t.Errorf("no reword asked for on a violation of the current wording: %+v", l.Rules[0])
	}
}
