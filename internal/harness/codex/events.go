package codex

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	eventsv1 "github.com/micahhausler/recall/api/events/v1"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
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
	Type        string        `json:"type"`
	Role        string        `json:"role"`
	Content     []contentItem `json:"content"`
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

// contentItem is one item of a message's content.
type contentItem struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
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

// itemTools are the tools each item_completed type records; a rollout
// with any of them is in code mode, where they are the tool events.
var itemTools = map[string]string{"CommandExecution": "exec_command", "FileChange": "apply_patch", "ImageView": "view_image"}

// itemTool is the tool an item_completed record stands for, or "".
func itemTool(it item) string {
	if it.Type == "Extension" {
		return it.Kind
	}
	return itemTools[it.Type]
}

// ReadSession parses one rollout into normalized events. A malformed line
// is skipped, as an active session can have a torn last line. Every line
// is read first, because where tool events come from depends on the whole
// rollout.
func (c *adapter) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), harness.MaxLine)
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
		codeMode = codeMode || l.Type == "event_msg" && p.Type == "item_completed" && itemTool(p.Item) != ""
		lines, pays = append(lines, l), append(pays, p)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	m := &mapper{session: session, host: host, codeMode: codeMode, recorded: recordedCalls(lines, pays),
		calls: map[string]call{}, skills: map[string]bool{}}
	for i, l := range lines {
		m.line(l, pays[i])
	}
	return m.out, nil
}

// recordedCalls are the direct calls an item_completed record stands for,
// by call id. Records carry no call id, so calls take the first unclaimed
// record of their tool in passes: of the same command between the call and
// its output, then, for a shell call whose output says it is still running,
// of the same command after, then, for a call whose command can't be read,
// of any command between the call and its output.
func recordedCalls(lines []line, pays []payload) map[string]bool {
	type record struct {
		at        int
		tool, key string
		claimed   bool
	}
	type direct struct {
		id        string
		at, until int
		tool, key string
		running   bool
	}
	var recs []*record
	var calls []*direct
	outputAt := map[string]int{}
	for i, p := range pays {
		switch {
		case lines[i].Type == "event_msg" && p.Type == "item_completed":
			if tool := itemTool(p.Item); tool != "" {
				recs = append(recs, &record{at: i, tool: tool, key: spaced(itemKey(p.Item))})
			}
		case lines[i].Type != "response_item":
		case p.Type == "function_call_output" || p.Type == "custom_tool_call_output":
			if _, ok := outputAt[p.CallID]; !ok {
				outputAt[p.CallID] = i
			}
		case (p.Type == "function_call" || p.Type == "custom_tool_call") && p.Name != codeTool:
			c := &direct{id: p.CallID, at: i, tool: p.Name}
			if shellTools[p.Name] {
				c.tool = "exec_command"
				k, _ := shellCommand(p.Name, p.Arguments)
				c.key = spaced(k)
			}
			calls = append(calls, c)
		}
	}
	for _, c := range calls {
		c.until = len(pays)
		if at, ok := outputAt[c.id]; ok && at > c.at {
			c.until, c.running = at, stillRunning(pays[at].Output)
		}
	}
	out := map[string]bool{}
	claim := func(c *direct, match func(r *record) bool) {
		if out[c.id] {
			return
		}
		for _, r := range recs {
			if !r.claimed && r.tool == c.tool && match(r) {
				r.claimed, out[c.id] = true, true
				return
			}
		}
	}
	for _, c := range calls {
		claim(c, func(r *record) bool { return r.at > c.at && r.at < c.until && r.key == c.key })
	}
	for _, c := range calls {
		if c.running {
			claim(c, func(r *record) bool { return r.at > c.until && r.key == c.key })
		}
	}
	for _, c := range calls {
		if c.key == "" {
			claim(c, func(r *record) bool { return r.at > c.at && r.at < c.until })
		}
	}
	return out
}

// stillRunning reports whether a shell output's header says its process
// is still running.
func stillRunning(raw json.RawMessage) bool {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = joinItems(raw)
	}
	head, _, _ := strings.Cut(s, "\nOutput:")
	for _, l := range strings.Split(head, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "Process running with session ID") {
			return true
		}
	}
	return false
}

// itemKey is what ties a record to its direct call: a command's line.
// spaced collapses runs of whitespace, so command lines compare by words.
func spaced(s string) string { return strings.Join(strings.Fields(s), " ") }

func itemKey(it item) string {
	if it.Type == "CommandExecution" {
		return commandLine(it.Command)
	}
	return ""
}

// call is a response item's tool call, for its output to repeat.
type call struct{ tool, input string }

type mapper struct {
	session, host string
	codeMode      bool
	recorded      map[string]bool // direct calls item_completed records stand for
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
		input := p.Arguments
		if p.Type == "custom_tool_call" {
			input = p.Input
		}
		raw := strings.Join(strings.Fields(input), " ")
		if p.Type == "function_call" {
			if cmd, ok := shellCommand(p.Name, p.Arguments); ok {
				raw = cmd
			}
		}
		c := call{tool: p.Name, input: toolInput(raw)}
		m.calls[p.CallID] = c
		// In code mode exec's tools come from item_completed; a direct
		// call counts unless a record stands for it.
		if m.codeMode && (p.Name == codeTool || m.recorded[p.CallID]) {
			return
		}
		m.toolCall(ts, c, raw, p.Name != "apply_patch")
	case "function_call_output", "custom_tool_call_output":
		c := m.calls[p.CallID]
		if m.codeMode && (c.tool == "" || m.recorded[p.CallID]) {
			return
		}
		text, ok := outputText(p.Output, shellTools[c.tool])
		// An exec result adds to its tools' events only when it failed.
		if m.codeMode && c.tool == codeTool && ok {
			return
		}
		m.toolResult(ts, c, ok, text)
	}
}

// codeTool is code mode's one tool, which runs the real tools in a script.
const codeTool = "exec"

// shellTools are the tools that run a command line.
var shellTools = map[string]bool{"exec_command": true, "shell": true, "shell_command": true}

// shellCommand is the command line a shell tool's JSON arguments carry:
// exec_command's cmd, shell's command argv, or shell_command's command.
func shellCommand(tool, args string) (string, bool) {
	if !shellTools[tool] {
		return "", false
	}
	var a struct {
		Cmd     string          `json:"cmd"`
		Command json.RawMessage `json:"command"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return "", false
	}
	if a.Cmd != "" {
		return a.Cmd, true
	}
	var argv []string
	if json.Unmarshal(a.Command, &argv) == nil && len(argv) > 0 {
		return commandLine(argv), true
	}
	var line string
	if json.Unmarshal(a.Command, &line) == nil && line != "" {
		return line, true
	}
	return "", false
}

func (m *mapper) message(ts string, p payload) {
	switch p.Role {
	case "user":
		if m.scripted {
			return
		}
		if text := typedPrompt(p.Content, p.Passthrough.Kinds); text != "" {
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

// toolCall emits a call, then a SkillInvoked for each skill whose SKILL.md
// the command is the first to read: Codex has no skill tool, and the model
// opens a skill by reading that file.
func (m *mapper) toolCall(ts string, c call, raw string, reads bool) {
	e := m.event(events.ToolCall, ts)
	e.Tool, e.Input = c.tool, c.input
	m.out = append(m.out, e)
	if !reads {
		return
	}
	for _, ref := range skillReads(raw) {
		if m.skills[ref.name] {
			continue
		}
		m.skills[ref.name] = true
		e.Kind, e.Skill, e.SkillDir = events.SkillInvoked, ref.name, ref.dir
		m.out = append(m.out, e)
	}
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
// items. ok is false for a nonzero exit code, a signal, or a timeout that
// the JSON or the text header reports, which leads the text, or for a
// script that failed, whose header is dropped. Only a shell tool's output
// with no "Output:" line has its first line read as the header.
func outputText(raw json.RawMessage, shell bool) (text string, ok bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		var wrapped struct {
			Output   string `json:"output"`
			Metadata struct {
				ExitCode *int `json:"exit_code"`
			} `json:"metadata"`
		}
		if json.Unmarshal([]byte(s), &wrapped) == nil && wrapped.Metadata.ExitCode != nil {
			return exited(*wrapped.Metadata.ExitCode, wrapped.Output)
		}
	} else {
		s = joinItems(raw)
	}
	if lead, body, found := headerStatus(s, shell); found {
		return lead + body, lead == ""
	}
	if body, failed := scriptFailed(s); failed {
		return body, false
	}
	return s, true
}

// joinItems is a list output's text items, joined by newlines.
func joinItems(raw json.RawMessage) string {
	var items []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &items)
	var b strings.Builder
	for _, it := range items {
		if it.Text == "" {
			continue
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(it.Text)
	}
	return b.String()
}

// exited is a command's output as code mode records it.
func exited(code int, output string) (string, bool) {
	if code != 0 {
		return fmt.Sprintf("Exit code %d\n", code) + output, false
	}
	return output, true
}

// Header lines that report how a command ended.
var (
	exitLineRE    = regexp.MustCompile(`(?i)^(?:process exited with code|exit code:?) (-?\d+)$`)
	signalLineRE  = regexp.MustCompile(`(?i)^(?:(?:process|command) )?(?:killed|terminated) by signal:? (\w+)`)
	timeoutLineRE = regexp.MustCompile(`(?i)^(?:(?:process|command) )?timed out\b`)
)

// headerStatus reads how a command ended from a text output's header: the
// lines above "Output:", or, with firstLine, the first line when there is
// none. lead is "" for exit code 0, else the failure line the body gets.
func headerStatus(s string, firstLine bool) (lead, body string, found bool) {
	head, body, ok := strings.Cut(s, "\nOutput:\n")
	if !ok {
		if head, ok = strings.CutSuffix(s, "\nOutput:"); !ok {
			if !firstLine {
				return "", "", false
			}
			head, body, _ = strings.Cut(s, "\n")
		}
	}
	for _, l := range strings.Split(head, "\n") {
		l = strings.TrimSpace(l)
		if m := exitLineRE.FindStringSubmatch(l); m != nil {
			code, _ := strconv.Atoi(m[1])
			if code == 0 {
				return "", body, true
			}
			return fmt.Sprintf("Exit code %d\n", code), body, true
		}
		if m := signalLineRE.FindStringSubmatch(l); m != nil {
			return "Killed by signal " + m[1] + "\n", body, true
		}
		if timeoutLineRE.MatchString(l) {
			return l + "\n", body, true
		}
	}
	return "", "", false
}

// scriptFailed is a failed exec script's output without its "Script
// failed" and wall-time header, which differs run to run.
func scriptFailed(s string) (body string, failed bool) {
	rest, ok := strings.CutPrefix(s, "Script failed")
	if !ok || rest != "" && rest[0] != '\n' {
		return "", false
	}
	rest = strings.TrimPrefix(rest, "\n")
	if strings.HasPrefix(rest, "Wall time") {
		_, rest, _ = strings.Cut(rest, "\n")
	}
	if rest == "Output:" || strings.HasPrefix(rest, "Output:\n") {
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, "Output:"), "\n")
	}
	if strings.TrimSpace(rest) == "" {
		return "Script failed", true
	}
	return rest, true
}
