package learn

import (
	"testing"

	"github.com/micahhausler/recall/internal/events"
)

// Commands that fail without output aren't one failure recurring.
func TestSilentExitsAreNotOneFailure(t *testing.T) {
	failed := func(cmd, output string) []events.Event {
		return []events.Event{
			{Kind: events.UserPrompt, Text: "go on"},
			{Kind: events.ToolResult, Tool: "Bash", Input: cmd, OK: events.Bool(false), Text: output},
		}
	}
	repeats := func(output string, cmds ...string) int {
		var window []SessionObservations
		for i, cmd := range cmds {
			so := session(string(rune('a'+i)), "2026-11-01")
			so.Prompts, so.Failures = 1, failuresOf(failed(cmd, output), "")
			window = append(window, so)
		}
		n := 0
		for _, so := range withRepeats(window, "", 3) {
			for _, o := range so.Observations {
				if o.Source == SourceRepeat {
					n++
				}
			}
		}
		return n
	}
	if n := repeats("Exit code 1", "pgrep -x syncd", "git diff --quiet", "[[ -f config.local.toml ]]"); n != 0 {
		t.Errorf("three unrelated silent exits count as one recurring failure in %d sessions", n)
	}
	// Codex reports some exit codes below zero.
	if n := repeats("Exit code -1\n", "sleep 600", "make serve", "tail -f build.log"); n != 0 {
		t.Errorf("three unrelated silent exits below zero count as one recurring failure in %d sessions", n)
	}
	// Nor is a signal, a timeout, or a failed script that printed nothing.
	for _, output := range []string{"Killed by signal 15\n", "command timed out after 10000 milliseconds\n", "Script failed"} {
		if n := repeats(output, "sleep 600", "make serve", "tail -f build.log"); n != 0 {
			t.Errorf("three unrelated commands that end %q count as one recurring failure in %d sessions", output, n)
		}
	}
	// One stored before silent exits were skipped isn't counted either.
	stored := []SessionObservations{session("a", "2026-11-01"), session("b", "2026-11-01"), session("c", "2026-11-01")}
	for i := range stored {
		stored[i].Prompts, stored[i].Failures = 1, []Signal{{Tool: "Bash", Input: "Exit code 1"}}
	}
	for _, so := range withRepeats(stored, "", 3) {
		for _, o := range so.Observations {
			if o.Source == SourceRepeat {
				t.Fatalf("a stored silent exit counts as a recurring failure: %s", o.Text)
			}
		}
	}
	// A failure that says something still recurs.
	for _, output := range []string{"Exit code 1\nnpm error Missing script: \"lint\"", "command timed out after 10000 milliseconds\nwaiting for port 8080", "Killed by signal 9\n3 tests ran"} {
		if n := repeats(output, "npm run lint", "npm run lint", "npm run lint"); n != 3 {
			t.Errorf("a failure that ends %q recurs in %d sessions, want 3", output, n)
		}
	}
}
