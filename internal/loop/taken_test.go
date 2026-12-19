package loop

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/events"
)

// One transcript that can't be read doesn't stop what reads every session:
// it is named and skipped.
func TestSessionReadersSkipAnUnreadableTranscript(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	clear, _ := json.Marshal(events.Event{Kind: events.BuiltinCommand, Timestamp: ts, Skill: "clear"})
	f := newFixture(t, map[string]string{"sess-good": string(clear) + "\n", "sess-torn": "{\"kind\":\n"})

	builtins, err := builtinCommands(f.env)
	if err != nil {
		t.Fatalf("builtinCommands = %v, want the unreadable transcript skipped", err)
	}
	if !builtins["clear"] {
		t.Errorf("builtins = %v, want clear from the readable session", builtins)
	}
	evs, err := ReadEvents(f.env, time.Time{})
	if err != nil {
		t.Fatalf("ReadEvents = %v, want the unreadable transcript skipped", err)
	}
	if len(evs) != 1 || evs[0].Session != "sess-good" {
		t.Errorf("events = %v, want sess-good's one event", evs)
	}
	skipped := 0
	for _, ev := range f.got {
		if s, ok := ev.(SessionSkipped); ok && strings.HasSuffix(s.Name, "sess-torn.jsonl") && s.Err != nil {
			skipped++
		}
	}
	if skipped != 2 {
		t.Errorf("SessionSkipped events naming sess-torn.jsonl = %d, want one per reader; events = %v", skipped, f.got)
	}
}
