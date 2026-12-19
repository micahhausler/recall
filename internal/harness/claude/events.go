package claude

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	eventsv1 "github.com/micahhausler/recall/api/events/v1"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/redact"
)

// line is one Claude Code transcript line; only metadata the mapping needs.
type line struct {
	Type               string          `json:"type"`
	Subtype            string          `json:"subtype"`
	Timestamp          string          `json:"timestamp"`
	CWD                string          `json:"cwd"`
	Entrypoint         string          `json:"entrypoint"`
	IsMeta             bool            `json:"isMeta"`
	SourceToolUseID    string          `json:"sourceToolUseID"`
	IsSidechain        bool            `json:"isSidechain"`
	IsCompactSummary   bool            `json:"isCompactSummary"`
	RequestedModel     string          `json:"requestedModel"`
	APIRefusalCategory string          `json:"apiRefusalCategory"`
	Message            json.RawMessage `json:"message"`
	Attachment         *attachment     `json:"attachment"`
}

// attachment is what the mapping reads of a line the harness adds beside
// the conversation: a queued_command from a person holds the words they
// typed while the agent worked.
type attachment struct {
	Type   string          `json:"type"`
	Mode   string          `json:"commandMode"`
	Prompt json.RawMessage `json:"prompt"`
	Origin struct {
		Kind string `json:"kind"`
	} `json:"origin"`
}

type message struct {
	Role        string          `json:"role"`
	Model       string          `json:"model"`
	StopReason  string          `json:"stop_reason"`
	StopDetails *stopDetails    `json:"stop_details"`
	Content     json.RawMessage `json:"content"`
}

type stopDetails struct {
	Type     string `json:"type"`
	Category string `json:"category"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
}

var commandNameRE = regexp.MustCompile(`<command-name>\s*/?([^<\s]+)\s*</command-name>`)
var commandArgsRE = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)

// pasteRE is a paste block at the start of a prompt.
var pasteRE = regexp.MustCompile(`(?s)^\s*<pasted_content\b[^>]*>.*?</pasted_content\b[^>]*>\s*`)

// afterPaste is what a person typed after the paste blocks a prompt opens
// with, and whether it opens with one.
func afterPaste(text string) (string, bool) {
	if !strings.HasPrefix(strings.TrimSpace(text), "<pasted_content") {
		return text, false
	}
	for {
		loc := pasteRE.FindStringIndex(text)
		if loc == nil {
			break
		}
		text = text[loc[1]:]
	}
	if strings.HasPrefix(strings.TrimSpace(text), "<pasted_content") {
		return "", true // a paste with no end tag
	}
	return strings.TrimSpace(text), true
}

// Sessions lists this harness's transcript files on disk.
func (c *adapter) Sessions() ([]harness.SessionFile, error) {
	return harness.SessionsUnder(c.source, filepath.Dir(c.source), func(rel string) bool {
		_, ok := c.SessionID(rel)
		return ok
	})
}

// ReadSessionFile reads one transcript from disk.
func (c *adapter) ReadSessionFile(path, host string) ([]events.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	session, _ := c.SessionID(path)
	return c.ReadSession(f, session, host)
}

// ReadSession parses one transcript stream into normalized events.
// A malformed line is skipped: transcripts are append-only and an active
// session can have a torn last line.
func (c *adapter) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), harness.MaxLine)
	var out []events.Event
	toolNames := map[string]toolCall{} // tool_use id -> the call
	pending := -1                      // the slash command whose kind the next lines settle
	skillCalls := map[string]int{}     // Skill tool_use id -> its event's index
	var queued []int                   // prompts read from queued_command attachments
	base := func(l *line) events.Event {
		return events.Event{
			Harness:   c.Name(),
			Host:      host,
			Session:   session,
			CWD:       l.CWD,
			Timestamp: l.Timestamp,
			Sidechain: l.IsSidechain,
		}
	}
	for sc.Scan() {
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			continue
		}
		var msg message
		if len(l.Message) > 0 {
			if err := json.Unmarshal(l.Message, &msg); err != nil {
				continue
			}
		}
		if pending >= 0 {
			pending = classifyCommand(&l, &msg, &out[pending], pending)
		}
		// A model-invoked skill's expansion points back at its Skill call.
		if idx, ok := skillCalls[l.SourceToolUseID]; ok && l.IsMeta {
			if dir, ok := skillBaseDir(contentText(msg.Content)); ok {
				out[idx].SkillDir = dir
			}
		}
		switch l.Type {
		case "attachment":
			if e, ok := queuedPrompt(&l, base); ok {
				queued = append(queued, len(out))
				out = append(out, e)
			}
		case "user":
			n := len(out)
			out = append(out, c.userEvents(&l, &msg, base, toolNames)...)
			if len(out) > n && out[len(out)-1].Kind == events.SlashCommand {
				pending = len(out) - 1
			}
		case "assistant":
			n := len(out)
			out = append(out, c.assistantEvents(&l, &msg, base, toolNames)...)
			// Skill events come out in the order of their tool_use blocks.
			next := n
			for _, b := range blocksOf(msg.Content) {
				if b.Type != "tool_use" || b.Name != "Skill" {
					continue
				}
				for next < len(out) && out[next].Kind != events.SkillInvoked {
					next++
				}
				if next < len(out) {
					skillCalls[b.ID] = next
					next++
				}
			}
		case "system":
			if l.APIRefusalCategory != "" {
				e := base(&l)
				e.Kind = events.Refusal
				e.Text = l.APIRefusalCategory
				out = append(out, e)
			}
		}
	}
	return onceQueued(out, queued), sc.Err()
}

// queuedPrompt reads what a person typed while the agent was working. The
// harness hands it to the model as a reminder and writes it to the
// transcript as a queued_command attachment, often with no user line.
func queuedPrompt(l *line, base func(*line) events.Event) (events.Event, bool) {
	a := l.Attachment
	if a == nil || a.Type != "queued_command" || a.Origin.Kind != "human" || orCLI(l.Entrypoint) == "sdk-cli" {
		return events.Event{}, false
	}
	if a.Mode != "" && a.Mode != "prompt" {
		return events.Event{}, false
	}
	text := strings.TrimSpace(contentText(a.Prompt))
	if text == "" || strings.HasPrefix(text, "<") {
		return events.Event{}, false
	}
	e := base(l)
	e.Kind = events.UserPrompt
	e.Role = "user"
	e.Text = text
	return e, true
}

// onceQueued drops a queued prompt that a user line also holds, as whole
// lines, so it counts once. queued are the queued prompts' indexes in out.
func onceQueued(out []events.Event, queued []int) []events.Event {
	if len(queued) == 0 {
		return out
	}
	from := map[int]bool{}
	for _, i := range queued {
		from[i] = true
	}
	var typed []string
	for i, e := range out {
		if e.Kind == events.UserPrompt && !from[i] {
			typed = append(typed, e.Text)
		}
	}
	kept := out[:0]
	for i, e := range out {
		if from[i] && slices.ContainsFunc(typed, func(t string) bool { return holdsLines(t, e.Text) }) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

// holdsLines reports whether text holds queued as whole lines, whatever
// space ends them.
func holdsLines(text, queued string) bool {
	lines := func(s string) string {
		parts := strings.Split(s, "\n")
		for i, p := range parts {
			parts[i] = strings.TrimSpace(p)
		}
		return "\n" + strings.Join(parts, "\n") + "\n"
	}
	return strings.Contains(lines(text), lines(queued))
}

const skillBaseDirPrefix = "Base directory for this skill:"

// skillBaseDir reads the directory from a skill expansion's first line.
func skillBaseDir(text string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), skillBaseDirPrefix)
	if !ok {
		return "", false
	}
	dir, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(dir), true
}

// classifyCommand settles a slash command from the line after it. The
// harness answers a built-in command with local command output, and expands
// a skill into a meta turn naming the skill's directory; neither needs a list
// of names. It returns the command's index while the command is still
// unsettled, or -1 once it's settled or the conversation has moved on.
func classifyCommand(l *line, msg *message, cmd *events.Event, idx int) int {
	switch l.Type {
	case "system":
		if l.Subtype == "local_command" {
			cmd.Kind = events.BuiltinCommand
			return -1
		}
	case "user":
		text := strings.TrimSpace(contentText(msg.Content))
		switch {
		case strings.HasPrefix(text, "<local-command-stdout>"):
			cmd.Kind = events.BuiltinCommand
			return -1
		case l.IsMeta && strings.HasPrefix(text, skillBaseDirPrefix):
			cmd.SkillDir, _ = skillBaseDir(text)
			return -1
		case l.IsMeta || text == "":
			return idx
		case strings.HasPrefix(text, "<"):
			if _, paste := afterPaste(text); paste {
				return -1 // a prompt that opens with a paste
			}
			return idx // caveats, reminders, and other wrappers in between
		}
		return -1
	case "assistant":
		return -1
	}
	return idx
}

// toolCall is what a later tool result needs from the call it answers.
type toolCall struct {
	name, input string
}

// toolInput summarizes a tool call's input in one line, redacted and cut.
func toolInput(name string, raw json.RawMessage) string {
	out, _ := redact.String(eventsv1.Summarize(name, raw))
	return eventsv1.TrimInput(out)
}

func (c *adapter) userEvents(l *line, msg *message, base func(*line) events.Event, toolNames map[string]toolCall) []events.Event {
	if l.IsMeta {
		return nil // harness bookkeeping, not something a person said
	}
	if l.IsCompactSummary {
		e := base(l)
		e.Kind = events.Compact
		e.Role = "user"
		e.Text = contentText(msg.Content)
		return []events.Event{e}
	}
	var out []events.Event
	// Tool results come back as user turns.
	for _, b := range blocksOf(msg.Content) {
		if b.Type != "tool_result" {
			continue
		}
		e := base(l)
		e.Kind = events.ToolResult
		e.Role = "user"
		e.Tool = toolNames[b.ToolUseID].name
		e.Input = toolNames[b.ToolUseID].input
		e.OK = events.Bool(!b.IsError)
		e.Text = contentText(b.Content)
		out = append(out, e)
	}
	text := contentText(msg.Content)
	if text == "" {
		return out
	}
	if m := commandNameRE.FindStringSubmatch(text); m != nil {
		e := base(l)
		e.Kind = events.SlashCommand
		e.Role = "user"
		e.Skill = m[1]
		if args := commandArgsRE.FindStringSubmatch(text); args != nil {
			e.Text = strings.TrimSpace(args[1])
		}
		return append(out, e)
	}
	if typed, paste := afterPaste(text); paste {
		if text = typed; text == "" {
			return out // a paste with nothing typed after it
		}
	} else if strings.HasPrefix(text, "<") {
		return out // command wrappers, local command output, reminders
	}
	if (orCLI(l.Entrypoint)) == "sdk-cli" {
		return out // a scripted `claude -p` run, not a typed prompt
	}
	e := base(l)
	e.Kind = events.UserPrompt
	e.Role = "user"
	e.Text = text
	return append(out, e)
}

func orCLI(entrypoint string) string {
	if entrypoint == "" {
		return "cli"
	}
	return entrypoint
}

func (c *adapter) assistantEvents(l *line, msg *message, base func(*line) events.Event, toolNames map[string]toolCall) []events.Event {
	model := msg.Model
	if l.RequestedModel != "" {
		model = l.RequestedModel
	}
	var out []events.Event
	for _, b := range blocksOf(msg.Content) {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			e := base(l)
			e.Kind = events.AssistantText
			e.Role = "assistant"
			e.Model = model
			e.Text = b.Text
			out = append(out, e)
		case "tool_use":
			call := toolCall{name: b.Name, input: toolInput(b.Name, b.Input)}
			toolNames[b.ID] = call
			e := base(l)
			e.Role = "assistant"
			e.Model = model
			e.Tool = b.Name
			e.Input = call.input
			if b.Name == "Skill" {
				e.Kind = events.SkillInvoked
				var in struct {
					Skill string `json:"skill"`
				}
				json.Unmarshal(b.Input, &in)
				e.Skill = in.Skill
			} else {
				e.Kind = events.ToolCall
			}
			out = append(out, e)
		}
	}
	if (msg.StopDetails != nil && msg.StopDetails.Type == "refusal") || msg.StopReason == "refusal" {
		e := base(l)
		e.Kind = events.Refusal
		e.Role = "assistant"
		e.Model = model
		if msg.StopDetails != nil {
			e.Text = msg.StopDetails.Category
		}
		out = append(out, e)
	}
	return out
}

// contentText joins the text blocks of a message content, which is either a
// plain string or a block list.
func contentText(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var parts []string
	for _, b := range blocksOf(content) {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func blocksOf(content json.RawMessage) []block {
	var blocks []block
	if len(content) == 0 || json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	return blocks
}
