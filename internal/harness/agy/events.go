package agy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	eventsv1 "github.com/micahhausler/recall/api/events/v1"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/redact"
)

type line struct {
	StepIndex int        `json:"step_index"`
	Source    string     `json:"source"`
	Type      string     `json:"type"`
	Status    string     `json:"status"`
	CreatedAt string     `json:"created_at"`
	Content   string     `json:"content"`
	Model     string     `json:"model"`
	ToolCalls []toolCall `json:"tool_calls"`
	ExitCode  *int       `json:"exit_code"`
	Error     string     `json:"error"`
}

type toolCall struct {
	Name string                     `json:"name"`
	Args map[string]json.RawMessage `json:"args"`
}

type pendingCall struct {
	tool, input string
}

var (
	userReqRE    = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	addMetaRE    = regexp.MustCompile(`(?s)<ADDITIONAL_METADATA>(.*?)</ADDITIONAL_METADATA>`)
	slashSkillRE = regexp.MustCompile(`(?s)/([^\s]+)\s+is a \[Slash Command\]:\s*<SKILL>.*?The path to the skill file is:\s*\n([^\n]+/SKILL\.md)`)
	skillPathRE  = regexp.MustCompile(`^(.*/([^/]+))/SKILL\.md$`)
	exitPrefixRE = regexp.MustCompile(`^Command exited with code -?\d+\.\n(?:\nCommand output:\n)?`)
)

// ReadSession parses one Antigravity transcript JSONL stream into normalized events.
func (a *adapter) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), harness.MaxLine)
	var out []events.Event
	var queue []pendingCall
	seenSkills := map[string]bool{}
	base := func(l *line) events.Event {
		return events.Event{
			Harness:   a.Name(),
			Host:      host,
			Session:   session,
			Timestamp: l.CreatedAt,
		}
	}
	for sc.Scan() {
		var l line
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch l.Type {
		case "USER_INPUT":
			if l.Source != "" && l.Source != "USER_EXPLICIT" {
				continue
			}
			req := extractUserRequest(l.Content)
			if name, args, dir, ok := parseSlashSkill(req, l.Content); ok {
				e := base(&l)
				e.Kind = events.SlashCommand
				e.Role = "user"
				e.Skill = name
				e.Text = args
				e.SkillDir = dir
				out = append(out, e)
				continue
			}
			if req == "" {
				continue
			}
			e := base(&l)
			e.Kind = events.UserPrompt
			e.Role = "user"
			e.Text = req
			out = append(out, e)
		case "SYSTEM_MESSAGE":
			continue
		case "PLANNER_RESPONSE":
			if strings.TrimSpace(l.Content) != "" {
				e := base(&l)
				e.Kind = events.AssistantText
				e.Role = "assistant"
				e.Model = l.Model
				e.Text = l.Content
				out = append(out, e)
			}
			for _, tc := range l.ToolCalls {
				in := toolInput(tc.Name, tc.Args)
				e := base(&l)
				e.Kind = events.ToolCall
				e.Role = "assistant"
				e.Model = l.Model
				e.Tool = tc.Name
				e.Input = in
				out = append(out, e)
				queue = append(queue, pendingCall{tool: tc.Name, input: in})
				if tc.Name == "read_file" || tc.Name == "view_file" {
					if name, dir, ok := skillReadTarget(tc.Args); ok && !seenSkills[name] {
						seenSkills[name] = true
						se := base(&l)
						se.Kind = events.SkillInvoked
						se.Role = "assistant"
						se.Model = l.Model
						se.Tool = tc.Name
						se.Input = in
						se.Skill = name
						se.SkillDir = dir
						out = append(out, se)
					}
				}
			}
			if l.Status == "ERROR" && isRefusal(l.Error) {
				e := base(&l)
				e.Kind = events.Refusal
				e.Role = "assistant"
				e.Model = l.Model
				e.Text = l.Error
				out = append(out, e)
			}
		case "GENERIC":
			var call pendingCall
			if len(queue) > 0 {
				call = queue[0]
				queue = queue[1:]
			}
			body := stripStepTimestamps(l.Content)
			e := base(&l)
			e.Kind = events.ToolResult
			e.Role = "user"
			e.Tool = call.tool
			e.Input = call.input
			if l.Status != "RUNNING" {
				ok := l.Status == "DONE" && l.Error == "" && (l.ExitCode == nil || *l.ExitCode == 0)
				if l.ExitCode != nil && *l.ExitCode != 0 {
					body = exitPrefixRE.ReplaceAllString(body, "")
					body = fmt.Sprintf("Exit code %d\n%s", *l.ExitCode, body)
				} else if !ok && strings.TrimSpace(body) == "" && l.Error != "" {
					body = l.Error
				}
				e.OK = events.Bool(ok)
			}
			e.Text = body
			out = append(out, e)
		case "CHECKPOINT", "COMPACT":
			if strings.TrimSpace(l.Content) != "" {
				e := base(&l)
				e.Kind = events.Compact
				e.Role = "assistant"
				e.Text = l.Content
				out = append(out, e)
			}
		}
	}
	return out, sc.Err()
}

func extractUserRequest(content string) string {
	if m := userReqRE.FindStringSubmatch(content); m != nil {
		return strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(content)
}

func parseSlashSkill(userReq, content string) (name, args, dir string, ok bool) {
	meta := addMetaRE.FindStringSubmatch(content)
	if meta == nil {
		return "", "", "", false
	}
	m := slashSkillRE.FindStringSubmatch(meta[1])
	if m == nil {
		return "", "", "", false
	}
	skillName := m[1]
	rest, matched := strings.CutPrefix(userReq, "/"+skillName)
	if !matched || (rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '\n') {
		return "", "", "", false
	}
	skillPath := strings.TrimSpace(m[2])
	return skillName, strings.TrimSpace(rest), path.Dir(filepath.ToSlash(skillPath)), true
}

func skillReadTarget(args map[string]json.RawMessage) (name, dir string, ok bool) {
	p := firstArg(args, "Path", "AbsolutePath", "TargetFile")
	if p == "" {
		return "", "", false
	}
	m := skillPathRE.FindStringSubmatch(filepath.ToSlash(p))
	if m == nil {
		return "", "", false
	}
	return m[2], m[1], true
}

func stripStepTimestamps(s string) string {
	for _, prefix := range []string{"Created At:", "Completed At:"} {
		if strings.HasPrefix(s, prefix) {
			if _, rest, ok := strings.Cut(s, "\n"); ok {
				s = rest
			} else {
				return ""
			}
		}
	}
	return s
}

func decodeArg(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		var inner string
		if json.Unmarshal([]byte(s), &inner) == nil {
			return inner
		}
		return s
	}
	return strings.TrimSpace(string(raw))
}

func firstArg(args map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		if v := decodeArg(args[k]); v != "" {
			return v
		}
	}
	return ""
}

func summarizeTool(name string, args map[string]json.RawMessage) string {
	var out string
	switch name {
	case "run_command":
		out = firstArg(args, "CommandLine", "command")
	case "read_file", "view_file", "edit_file", "write_file",
		"replace_file_content", "multi_replace_file_content", "write_to_file",
		"view_file_outline", "view_code_item":
		out = firstArg(args, "Path", "TargetFile", "AbsolutePath", "file_path")
	case "grep_search":
		q := firstArg(args, "Query", "pattern")
		p := firstArg(args, "SearchPath", "path")
		if q != "" && p != "" {
			out = q + " in " + p
		} else if q != "" {
			out = q
		} else {
			out = p
		}
	case "find_by_name":
		pat := firstArg(args, "Pattern", "pattern")
		dir := firstArg(args, "SearchDirectory", "path")
		if pat != "" && dir != "" {
			out = pat + " in " + dir
		} else if pat != "" {
			out = pat
		} else {
			out = dir
		}
	case "list_dir":
		out = firstArg(args, "DirectoryPath", "path")
	case "search_web":
		out = firstArg(args, "query", "Query")
	case "read_url_content":
		out = firstArg(args, "Url", "url")
	case "invoke_subagent":
		out = firstArg(args, "Role", "TypeName", "Prompt")
	case "call_mcp_tool":
		srv := firstArg(args, "ServerName")
		tn := firstArg(args, "ToolName")
		if srv != "" && tn != "" {
			out = srv + "/" + tn
		} else {
			out = firstArg(args, "ToolName", "ServerName")
		}
	default:
		if len(args) > 0 {
			keys := make([]string, 0, len(args))
			for k := range args {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			flat := make(map[string]string, len(args))
			for _, k := range keys {
				flat[k] = decodeArg(args[k])
			}
			if b, err := json.Marshal(flat); err == nil {
				out = string(b)
			}
		}
	}
	return strings.Join(strings.Fields(out), " ")
}

func toolInput(name string, args map[string]json.RawMessage) string {
	out, _ := redact.String(summarizeTool(name, args))
	return eventsv1.TrimInput(out)
}

var refusalHints = []string{"safety", "refusal", "prohibited", "policy_violation", "content_filter", "recitation", "blocked"}

func isRefusal(errText string) bool {
	lower := strings.ToLower(errText)
	for _, h := range refusalHints {
		if strings.Contains(lower, h) {
			return true
		}
	}
	return false
}
