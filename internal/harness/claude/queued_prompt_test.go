package claude_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/events"
)

func queuedPrompts(t *testing.T, transcript string) []string {
	t.Helper()
	evs, err := open(t, t.TempDir()).ReadSession(strings.NewReader(transcript), "s1", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, e := range evs {
		if e.Kind == events.UserPrompt {
			prompts = append(prompts, e.Text)
		}
	}
	return prompts
}

// What the owner types while the agent works is a queued_command
// attachment, often with no user line.
func TestQueuedOwnerWordsArePrompts(t *testing.T) {
	const midTurn = `{"type":"user","uuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:00Z","cwd":"/home/you/src/project","message":{"role":"user","content":"format the config files"}}
{"type":"assistant","uuid":"u2","parentUuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:02Z","cwd":"/home/you/src/project","message":{"role":"assistant","model":"claude-new-1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"fmt --spaces config"}}]}}
{"type":"attachment","uuid":"u3","parentUuid":"u2","sessionId":"s1","timestamp":"2026-11-01T10:00:05Z","cwd":"/home/you/src/project","isSidechain":false,"renderedRole":"system","rendered":[{"content":"<system-reminder>\nThe user sent a new message while you were working:\nstop, use tabs not spaces in config files\n</system-reminder>"}],"attachment":{"type":"queued_command","commandMode":"prompt","humanTurn":true,"origin":{"kind":"human"},"prompt":"stop, use tabs not spaces in config files","source_uuid":"q1","delivery_id":"d1","timestamp":"2026-11-01T10:00:04Z"}}
{"type":"user","uuid":"u4","parentUuid":"u3","sessionId":"s1","timestamp":"2026-11-01T10:00:06Z","cwd":"/home/you/src/project","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"done"}]}}
{"type":"attachment","uuid":"u5","parentUuid":"u4","sessionId":"s1","timestamp":"2026-11-01T10:00:07Z","cwd":"/home/you/src/project","attachment":{"type":"queued_command","commandMode":"task-notification","origin":{"kind":"task-notification"},"prompt":"<task-notification>a background task finished</task-notification>","source_uuid":"q2"}}
`
	got := queuedPrompts(t, midTurn)
	if len(got) != 2 || got[1] != "stop, use tabs not spaces in config files" {
		t.Errorf("prompts = %q, want the typed prompt and the words the owner queued mid-turn", got)
	}

	// The same words written again as a user line count once.
	const repeated = `{"type":"attachment","uuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:00Z","cwd":"/home/you/src/project","attachment":{"type":"queued_command","commandMode":"prompt","humanTurn":true,"origin":{"kind":"human"},"prompt":"also run the linter","source_uuid":"q1"}}
{"type":"user","uuid":"u2","parentUuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:01Z","cwd":"/home/you/src/project","message":{"role":"user","content":"also run the linter"}}
`
	if got := queuedPrompts(t, repeated); len(got) != 1 || got[0] != "also run the linter" {
		t.Errorf("prompts = %q, want the repeated words once", got)
	}

	// Only a person's message is a prompt.
	const others = `{"type":"attachment","uuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:00Z","cwd":"/home/you/src/project","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"peer"},"prompt":"another agent says hello there","source_uuid":"q1"}}
{"type":"attachment","uuid":"u2","parentUuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:01Z","cwd":"/home/you/src/project","attachment":{"type":"queued_command","commandMode":"bash","origin":{"kind":"human"},"prompt":"ls -la internal","source_uuid":"q2"}}
{"type":"attachment","uuid":"u3","parentUuid":"u2","sessionId":"s1","timestamp":"2026-11-01T10:00:02Z","cwd":"/home/you/src/project","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":"<local-command-stdout>ok</local-command-stdout>","source_uuid":"q3"}}
{"type":"attachment","uuid":"u4","parentUuid":"u3","sessionId":"s1","timestamp":"2026-11-01T10:00:03Z","cwd":"/home/you/src/project","attachment":{"type":"todo_reminder","prompt":"keep the list current"}}
`
	if got := queuedPrompts(t, others); len(got) != 0 {
		t.Errorf("prompts = %q, want none from another agent, a shell command, a wrapper, or another attachment", got)
	}
}

// A queued message counts once only when a user line holds it as whole
// lines; words that only appear inside another prompt are not a repeat.
func TestQueuedOwnerWordsInsideAnotherPrompt(t *testing.T) {
	const attachment = `{"type":"attachment","uuid":"u3","parentUuid":"u2","sessionId":"s1","timestamp":"2026-11-01T10:00:05Z","cwd":"/home/you/src/project","attachment":{"type":"queued_command","commandMode":"prompt","humanTurn":true,"origin":{"kind":"human"},"prompt":%q,"source_uuid":"q1"}}` + "\n"
	const user = `{"type":"user","uuid":%q,"sessionId":"s1","timestamp":%q,"cwd":"/home/you/src/project","message":{"role":"user","content":%q}}` + "\n"
	for _, tc := range []struct {
		name, first, queued, later string
		want                       int
	}{
		{"a word of the first prompt", "start the server and do not stop it until the tests pass", "stop", "", 2},
		{"a phrase of a later prompt", "fix the flaky test", "use the race detector", "next time use the race detector from the start", 3},
		{"a line of a later prompt", "fix the flaky test", "use the race detector", "also update the docs\nuse the race detector", 2},
		{"a later prompt", "fix the flaky test", "use the race detector", "use the race detector", 2},
		{"a line of a later prompt that ends in spaces", "fix the flaky test", "use the race detector", "use the race detector  \r\nand update the docs", 2},
	} {
		transcript := fmt.Sprintf(user, "u1", "2026-11-01T10:00:00Z", tc.first) + fmt.Sprintf(attachment, tc.queued)
		if tc.later != "" {
			transcript += fmt.Sprintf(user, "u4", "2026-11-01T10:00:09Z", tc.later)
		}
		if got := queuedPrompts(t, transcript); len(got) != tc.want {
			t.Errorf("%s: prompts = %q, want %d", tc.name, got, tc.want)
		}
	}
}
