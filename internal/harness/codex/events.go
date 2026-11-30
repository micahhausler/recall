package codex

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	eventsv1 "github.com/micahhausler/recall/api/events/v1"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/redact"
)

// line is one rollout line.
type line struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type sessionMeta struct {
	CWD          string          `json:"cwd"`
	Source       json.RawMessage `json:"source"`
	ThreadSource string          `json:"thread_source"`
}

type turnContext struct {
	CWD   string `json:"cwd"`
	Model string `json:"model"`
}

// payload is a response_item's or event_msg's payload, or a compacted
// line's; only the fields the mapping reads.
type payload struct {
	Type    string `json:"type"`
	Role    string `json:"role"`
	Content []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	Passthrough struct {
		Kinds []string `json:"content_item_kinds"`
	} `json:"internal_chat_message_metadata_passthrough"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     string          `json:"input"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	Item      item            `json:"item"`
	Message   string          `json:"message"`
}

// item is an item_completed event's tool record.
type item struct {
	Type             string                     `json:"type"`
	Command          []string                   `json:"command"`
	ExitCode         *int                       `json:"exit_code"`
	Status           string                     `json:"status"`
	AggregatedOutput string                     `json:"aggregated_output"`
	Changes          map[string]json.RawMessage `json:"changes"`
	Stderr           string                     `json:"stderr"`
	Path             string                     `json:"path"`
	Kind             string                     `json:"kind"`
	Query            string                     `json:"query"`
}

// toolItems are the item_completed types that record a tool; a rollout
// with any of them is in code mode, where they are the tool events.
var toolItems = []string{"CommandExecution", "FileChange", "ImageView", "Extension"}

// ReadSession parses one rollout into normalized events. A malformed line
// is skipped, as an active session can have a torn last line. Every line
// is read first, because where tool events come from depends on the whole
// rollout.
func (c *adapter) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), 32*1024*1024)
	var lines []line
	var pays []payload
	codeMode := false
	for sc.Scan() {
		var l line
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		var p payload
		_ = json.Unmarshal(l.Payload, &p)
		if l.Type == "event_msg" && p.Type == "item_completed" && slices.Contains(toolItems, p.Item.Type) {
			codeMode = true
		}
		lines, pays = append(lines, l), append(pays, p)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	m := &mapper{session: session, host: host, codeMode: codeMode, calls: map[string]call{}, skills: map[string]bool{}}
	for i, l := range lines {
		m.line(l, pays[i])
	}
	return m.out, nil
}

// call is a response item's tool call, for its output to repeat.
type call struct{ tool, input string }

type mapper struct {
	session, host string
	codeMode      bool
	cwd, model    string
	sidechain     bool
	scripted      bool
	calls         map[string]call
	skills        map[string]bool // skills already read this session
	out           []events.Event
}

func (m *mapper) event(kind events.Kind, ts string) events.Event {
	role := "assistant"
	if kind == events.UserPrompt || kind == events.ToolResult {
		role = "user"
	}
	e := events.Event{Harness: config.HarnessCodex, Host: m.host, Session: m.session, CWD: m.cwd,
		Timestamp: ts, Kind: kind, Role: role, Sidechain: m.sidechain}
	if role == "assistant" {
		e.Model = m.model
	}
	return e
}

func (m *mapper) line(l line, p payload) {
	switch l.Type {
	case "session_meta":
		var s sessionMeta
		if json.Unmarshal(l.Payload, &s) != nil {
			return
		}
		m.cwd = s.CWD
		var src string
		isString := json.Unmarshal(s.Source, &src) == nil
		subagent := len(s.Source) > 0 && s.Source[0] == '{'
		m.sidechain = subagent || (s.ThreadSource != "" && s.ThreadSource != "user")
		m.scripted = isString && src == "exec"
	case "turn_context":
		var t turnContext
		if json.Unmarshal(l.Payload, &t) != nil {
			return
		}
		if t.CWD != "" {
			m.cwd = t.CWD
		}
		if t.Model != "" {
			m.model = t.Model
		}
	case "compacted":
		e := m.event(events.Compact, l.Timestamp)
		e.Text = p.Message
		m.out = append(m.out, e)
	case "response_item":
		m.responseItem(l.Timestamp, p)
	case "event_msg":
		if p.Type == "item_completed" && m.codeMode {
			m.item(l.Timestamp, p.Item)
		}
	}
}

func (m *mapper) responseItem(ts string, p payload) {
	switch p.Type {
	case "message":
		m.message(ts, p)
	case "function_call", "custom_tool_call":
		if m.codeMode {
			return
		}
		input := p.Arguments
		if p.Type == "custom_tool_call" {
			input = p.Input
		}
		raw := strings.Join(strings.Fields(input), " ")
		c := call{tool: p.Name, input: toolInput(raw)}
		m.calls[p.CallID] = c
		m.toolCall(ts, c, raw, p.Name != "apply_patch")
	case "function_call_output", "custom_tool_call_output":
		if m.codeMode {
			return
		}
		c := m.calls[p.CallID]
		text, ok := outputText(p.Output)
		m.toolResult(ts, c, ok, text)
	}
}

func (m *mapper) message(ts string, p payload) {
	switch p.Role {
	case "user":
		if m.scripted {
			return
		}
		var parts []string
		for _, ci := range p.Content {
			if ci.Type == "input_text" {
				parts = append(parts, ci.Text)
			}
		}
		if text := typedPrompt(strings.Join(parts, "\n"), p.Passthrough.Kinds); text != "" {
			e := m.event(events.UserPrompt, ts)
			e.Text = text
			m.out = append(m.out, e)
		}
	case "assistant":
		for _, ci := range p.Content {
			switch {
			case ci.Type == "refusal":
				e := m.event(events.Refusal, ts)
				e.Text = ci.Refusal
				m.out = append(m.out, e)
			case ci.Type == "output_text" && strings.TrimSpace(ci.Text) != "":
				e := m.event(events.AssistantText, ts)
				e.Text = ci.Text
				m.out = append(m.out, e)
			}
		}
	}
}

// item maps one item_completed tool record to a call and its result.
func (m *mapper) item(ts string, it item) {
	var c call
	ok := true
	var text, raw string
	switch it.Type {
	case "CommandExecution":
		raw = commandLine(it.Command)
		c = call{tool: "exec_command", input: toolInput(raw)}
		switch {
		case it.ExitCode != nil:
			ok = *it.ExitCode == 0
		default:
			ok = it.Status == "completed"
		}
		text = it.AggregatedOutput
		if it.ExitCode != nil && *it.ExitCode != 0 {
			text = fmt.Sprintf("Exit code %d\n", *it.ExitCode) + text
		}
	case "FileChange":
		paths := make([]string, 0, len(it.Changes))
		for p := range it.Changes {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		c = call{tool: "apply_patch", input: toolInput(strings.Join(paths, " "))}
		ok = it.Status == "completed"
		if !ok {
			text = it.Stderr
		}
	case "ImageView":
		c = call{tool: "view_image", input: toolInput(it.Path)}
	case "Extension":
		c = call{tool: it.Kind, input: toolInput(it.Query)}
	default:
		return
	}
	m.toolCall(ts, c, raw, it.Type == "CommandExecution")
	m.toolResult(ts, c, ok, text)
}

// toolCall emits a call, or a SkillInvoked for the first command that
// reads a skill's SKILL.md: Codex has no skill tool, and the model opens a
// skill by reading that file.
func (m *mapper) toolCall(ts string, c call, raw string, reads bool) {
	e := m.event(events.ToolCall, ts)
	e.Tool, e.Input = c.tool, c.input
	if name, dir, found := skillRead(raw); reads && found && !m.skills[name] {
		m.skills[name] = true
		e.Kind, e.Skill, e.SkillDir = events.SkillInvoked, name, dir
	}
	m.out = append(m.out, e)
}

func (m *mapper) toolResult(ts string, c call, ok bool, text string) {
	e := m.event(events.ToolResult, ts)
	e.Tool, e.Input, e.OK, e.Text = c.tool, c.input, events.Bool(ok), text
	m.out = append(m.out, e)
}

// commandLine is the command a person would read: the script when argv is
// <shell> -lc <script>, else argv joined.
func commandLine(argv []string) string {
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

// toolInput is a tool input as the claude adapter keeps one: redacted,
// then trimmed.
func toolInput(s string) string {
	out, _ := redact.String(s)
	return eventsv1.TrimInput(out)
}

// outputText reads a response item's tool output: a JSON string, which may
// itself be {"output", "metadata": {"exit_code"}}, or a list of content
// items. ok is false for a nonzero exit code or a script that failed.
func outputText(raw json.RawMessage) (text string, ok bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		var wrapped struct {
			Output   string `json:"output"`
			Metadata struct {
				ExitCode *int `json:"exit_code"`
			} `json:"metadata"`
		}
		if json.Unmarshal([]byte(s), &wrapped) == nil && wrapped.Metadata.ExitCode != nil {
			return wrapped.Output, *wrapped.Metadata.ExitCode == 0
		}
		return s, !strings.HasPrefix(s, "Script failed")
	}
	var items []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &items)
	var parts []string
	for _, it := range items {
		if it.Text != "" {
			parts = append(parts, it.Text)
		}
	}
	text = strings.Join(parts, "\n")
	return text, !strings.HasPrefix(text, "Script failed")
}
