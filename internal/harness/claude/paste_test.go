package claude_test

import (
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/events"
)

// A prompt that opens with a paste is a prompt of what was typed after it.
func TestPromptThatOpensWithAPaste(t *testing.T) {
	const paste = `<pasted_content id=\"ab12\">\nFAIL: TestParse\n</pasted_content id=\"ab12\">`
	for name, c := range map[string]struct{ content, want string }{
		"paste then typed": {paste + `\n\nwhy does this fail?`, "why does this fail?"},
		"two pastes":       {paste + `\n` + paste + `\nand this one?`, "and this one?"},
		"paste only":       {paste, ""},
		"no end tag":       {`<pasted_content id=\"ab12\">\nFAIL`, ""},
		"typed angle":      {`<Button> ignores clicks in the header, fix it`, ""},
		"reminder":         {`<system-reminder>x</system-reminder>`, ""},
	} {
		line := `{"type":"user","timestamp":"2026-11-01T00:00:01Z","cwd":"/w","entrypoint":"cli","message":{"role":"user","content":"` + c.content + `"}}` + "\n"
		evs, err := open(t, t.TempDir()).ReadSession(strings.NewReader(line), "s", "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case c.want == "" && len(evs) != 0:
			t.Errorf("%s: events = %+v, want none", name, evs)
		case c.want != "" && (len(evs) != 1 || evs[0].Kind != events.UserPrompt || evs[0].Text != c.want):
			t.Errorf("%s: events = %+v, want one user_prompt %q", name, evs, c.want)
		}
	}
}

// A prompt that opens with a paste settles the slash command before it.
func TestPasteSettlesAnEarlierCommand(t *testing.T) {
	lines := `{"type":"user","timestamp":"2026-11-01T00:00:01Z","cwd":"/w","entrypoint":"cli","message":{"role":"user","content":"<command-name>/review</command-name>"}}
{"type":"user","timestamp":"2026-11-01T00:00:02Z","cwd":"/w","entrypoint":"cli","message":{"role":"user","content":"<pasted_content id=\"ab12\">\nx\n</pasted_content id=\"ab12\">\nlook at this"}}
{"type":"user","timestamp":"2026-11-01T00:00:03Z","cwd":"/w","entrypoint":"cli","message":{"role":"user","content":"<local-command-stdout>done</local-command-stdout>"}}
`
	evs, err := open(t, t.TempDir()).ReadSession(strings.NewReader(lines), "s", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Kind != events.SlashCommand || evs[1].Kind != events.UserPrompt || evs[1].Text != "look at this" {
		t.Errorf("events = %+v, want the slash command left as it was and the typed prompt", evs)
	}
}
