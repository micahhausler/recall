package codex

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
)

// ev is the part of an event the fixture tests compare.
type ev struct {
	kind              events.Kind
	tool, input, text string
	ok                string // "", "true", or "false"
	skill, model, cwd string
}

func read(t *testing.T, name string) []events.Event {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	evs, err := (&adapter{}).ReadSession(f, "s", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Harness != config.HarnessCodex || e.Host != "laptop-a" || e.Session != "s" || e.Timestamp == "" {
			t.Errorf("%s: event %+v", name, e)
		}
	}
	return evs
}

func pick(evs []events.Event) []ev {
	out := make([]ev, len(evs))
	for i, e := range evs {
		ok := ""
		if e.OK != nil {
			ok = map[bool]string{true: "true", false: "false"}[*e.OK]
		}
		out[i] = ev{e.Kind, e.Tool, e.Input, e.Text, ok, e.Skill, e.Model, e.CWD}
	}
	return out
}

func check(t *testing.T, name string, got []events.Event, want []ev) {
	t.Helper()
	g := pick(got)
	if len(g) != len(want) {
		t.Fatalf("%s: %d events, want %d:\n%+v", name, len(g), len(want), g)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Errorf("%s event %d:\n got %+v\nwant %+v", name, i, g[i], want[i])
		}
	}
}

const app = "/home/you/src/app"

// A code-mode rollout: tool events come from item_completed only, typed
// prompts only, and each turn_context moves cwd and model.
func TestPlain(t *testing.T) {
	const m1, m2 = "gpt-example-1", "gpt-example-2"
	call := func(tool, in string) ev { return ev{kind: events.ToolCall, tool: tool, input: in, model: m1, cwd: app} }
	result := func(tool, in, ok, text string) ev {
		return ev{kind: events.ToolResult, tool: tool, input: in, ok: ok, text: text, cwd: app}
	}
	evs := read(t, "plain.jsonl")
	check(t, "plain", evs, []ev{
		{kind: events.UserPrompt, text: "Run the tests and fix the failing one.", cwd: app},
		{kind: events.AssistantText, text: "I'll run the tests first.", model: m1, cwd: app},
		call("exec_command", "go test ./..."),
		result("exec_command", "go test ./...", "true", "ok  \texample.com/you/app\t0.1s\n"),
		call("exec_command", "go vet ./..."),
		result("exec_command", "go vet ./...", "false", "Exit code 1\n./main.go:3:2: undefined: foo\n"),
		call("exec_command", "grep -rn TODO internal/"),
		result("exec_command", "grep -rn TODO internal/", "false", "Exit code 1\n"),
		call("apply_patch", app+"/bar.go "+app+"/main.go"),
		result("apply_patch", app+"/bar.go "+app+"/main.go", "true", ""),
		call("view_image", app+"/screenshot.png"),
		result("view_image", app+"/screenshot.png", "true", ""),
		call("web.search", "go vet undefined name"),
		result("web.search", "go vet undefined name", "true", ""),
		{kind: events.UserPrompt, text: "Now update the README.", cwd: app + "/docs"},
		{kind: events.AssistantText, text: "Fixed the call in main.go and updated the README.", model: m2, cwd: app + "/docs"},
	})
	for _, e := range evs {
		if e.Sidechain || (e.Role == "user") != (e.Kind == events.UserPrompt || e.Kind == events.ToolResult) {
			t.Errorf("event %+v", e)
		}
	}
}

// A rollout from before item_completed and content kinds: tool events come
// from the response items, and tagged user messages aren't prompts.
func TestLegacy(t *testing.T) {
	const m = "gpt-example-1"
	ls := `{"command": ["bash", "-lc", "ls -la"], "workdir": "/home/you/src/app"}`
	build := `{"command": ["bash", "-lc", "go build ./..."], "workdir": "/home/you/src/app"}`
	check(t, "legacy", read(t, "legacy.jsonl"), []ev{
		{kind: events.UserPrompt, text: "List the files, then check the build.", cwd: app},
		{kind: events.ToolCall, tool: "shell", input: ls, model: m, cwd: app},
		{kind: events.ToolResult, tool: "shell", input: ls, ok: "true", text: "main.go\nbar.go\n", cwd: app},
		{kind: events.ToolCall, tool: "shell", input: build, model: m, cwd: app},
		{kind: events.ToolResult, tool: "shell", input: build, ok: "false", text: "./main.go:3:2: undefined: foo\n", cwd: app},
		{kind: events.AssistantText, text: "The build fails in main.go.", model: m, cwd: app},
	})
}

// A subagent's rollout, such as a guardian review, is all sidechain.
func TestSubagent(t *testing.T) {
	evs := read(t, "subagent.jsonl")
	if len(evs) != 2 || evs[0].Kind != events.UserPrompt {
		t.Fatalf("events %+v", evs)
	}
	for _, e := range evs {
		if !e.Sidechain {
			t.Errorf("not a sidechain: %+v", e)
		}
	}
}

// A `codex exec` run's stdin isn't a typed prompt.
func TestExec(t *testing.T) {
	evs := read(t, "exec.jsonl")
	if len(evs) != 1 || evs[0].Kind != events.AssistantText {
		t.Errorf("events %+v", pick(evs))
	}
}

// The first command that reads a skill's SKILL.md invokes it; later reads
// and an edit stay tool calls.
func TestSkill(t *testing.T) {
	evs := read(t, "skill.jsonl")
	var kinds []events.Kind
	for _, e := range evs {
		if e.Kind != events.ToolResult {
			kinds = append(kinds, e.Kind)
		}
	}
	want := []events.Kind{events.UserPrompt, events.SkillInvoked, events.ToolCall, events.ToolCall, events.AssistantText}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	s := evs[1]
	if s.Skill != "demo" || s.SkillDir != "/home/you/.codex/skills/demo" || s.Tool != "exec_command" || !strings.HasPrefix(s.Input, "sed -n") {
		t.Errorf("skill event %+v", s)
	}
	if evs[5].Tool != "apply_patch" {
		t.Errorf("edit event %+v", evs[5])
	}
}

func TestRefusalAndCompact(t *testing.T) {
	const m = "gpt-example-1"
	check(t, "refusal", read(t, "refusal.jsonl"), []ev{
		{kind: events.UserPrompt, text: "Write something it won't.", cwd: app},
		{kind: events.Refusal, text: "I can't help with that.", model: m, cwd: app},
		{kind: events.Compact, text: "Summary of the earlier turns.", model: m, cwd: app},
		{kind: events.UserPrompt, text: "Carry on.", cwd: app},
	})
}

// Tool inputs are redacted.
func TestToolInputRedacted(t *testing.T) {
	line := `{"timestamp":"2026-11-02T10:00:00.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc","curl -H 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123456789' https://example.com"],"status":"completed","exit_code":0,"aggregated_output":""}}}`
	evs, err := (&adapter{}).ReadSession(strings.NewReader(line), "s", "laptop-a")
	if err != nil || len(evs) != 2 {
		t.Fatalf("events %+v, %v", evs, err)
	}
	if strings.Contains(evs[0].Input, "abcdefghijklmnopqrstuvwxyz") || !strings.Contains(evs[0].Input, "REDACTED") {
		t.Errorf("input = %q", evs[0].Input)
	}
}

func TestTypedPrompt(t *testing.T) {
	for _, tc := range []struct {
		text  string
		kinds []string
		want  string
	}{
		{"fix it", []string{"user.text"}, "fix it"},
		{"<environment_context/>", []string{"environments.environment_context"}, ""},
		{"fix it", []string{"user.text", "user.image"}, ""},
		{"<turn_aborted>", nil, ""},
		{"  ", nil, ""},
		{"fix it", nil, "fix it"},
	} {
		if got := typedPrompt(tc.text, tc.kinds); got != tc.want {
			t.Errorf("typedPrompt(%q, %v) = %q, want %q", tc.text, tc.kinds, got, tc.want)
		}
	}
}

func TestSessionID(t *testing.T) {
	a := &adapter{}
	const id = "0b8e2c1a-1111-4aaa-8bbb-000000000001"
	for _, p := range []string{
		"sessions/2026/11/02/rollout-2026-11-02T10-00-00-" + id + ".jsonl",
		"/home/you/.codex/sessions/2026/11/02/rollout-2026-11-02T10-00-00-" + id + ".jsonl",
	} {
		if got, ok := a.SessionID(p); !ok || got != id {
			t.Errorf("SessionID(%q) = %q, %v", p, got, ok)
		}
	}
	for _, p := range []string{
		"sessions/2026/11/02/rollout-2026-11-02T10-00-00-" + id + ".json",
		"sessions/2026/11/02/" + id + ".jsonl",
		"sessions/2026/11/02/rollout-2026-11-02T10-00-00-not-a-uuid.jsonl",
		"history.jsonl",
	} {
		if _, ok := a.SessionID(p); ok {
			t.Errorf("SessionID(%q) accepted", p)
		}
	}
}

func TestSessionsAndWeekFiles(t *testing.T) {
	home := t.TempDir()
	src := filepath.Join(home, ".codex", "sessions")
	day := filepath.Join(src, "2026", "11", "02")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(day, "rollout-2026-11-02T10-00-00-0b8e2c1a-1111-4aaa-8bbb-000000000001.jsonl")
	other := filepath.Join(day, "notes.txt")
	when := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	for _, p := range []string{rollout, other} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	h, err := New(config.HarnessSettings{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := h.Sessions(); err != nil || !slices.Equal(got, []string{rollout}) {
		t.Errorf("Sessions = %v, %v", got, err)
	}
	got, err := h.WeekFiles(when.Add(-time.Hour), when.Add(time.Hour))
	if err != nil || !slices.Equal(got, []string{"sessions/2026/11/02/notes.txt", "sessions/2026/11/02/rollout-2026-11-02T10-00-00-0b8e2c1a-1111-4aaa-8bbb-000000000001.jsonl"}) {
		t.Errorf("WeekFiles = %v, %v", got, err)
	}
	if got, _ := h.WeekFiles(when.Add(time.Hour), when.Add(2*time.Hour)); len(got) != 0 {
		t.Errorf("WeekFiles outside the week = %v", got)
	}
}

func TestContextFiles(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".codex")
	h := &adapter{source: filepath.Join(home, "sessions")}
	if got := h.ContextFiles(); len(got) != 0 {
		t.Errorf("neither: %v", got)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	main, override := filepath.Join(home, "AGENTS.md"), filepath.Join(home, "AGENTS.override.md")
	if err := os.WriteFile(main, []byte("# Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := h.ContextFiles(); !slices.Equal(got, []string{main}) {
		t.Errorf("main: %v", got)
	}
	if err := os.WriteFile(override, []byte("# Override\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := h.ContextFiles(); !slices.Equal(got, []string{override}) {
		t.Errorf("override: %v", got)
	}
}

func TestMemories(t *testing.T) {
	if m, err := (&adapter{}).Memories(); m != nil || err != nil {
		t.Errorf("Memories = %v, %v", m, err)
	}
}

func TestParseSkills(t *testing.T) {
	answer := `{"id":1,"result":{"userAgent":"recall/1","codexHome":"/home/you/.codex"}}
{"method":"remoteControl/status/changed","params":{"status":"disabled"}}
{"id":2,"result":{"data":[{"cwd":"/home/you/src/app","skills":[{"name":"demo","enabled":true},{"name":"off","enabled":false},{"name":"recall:keep","enabled":true}],"errors":[]}]}}
`
	got, err := parseSkills(strings.NewReader(answer))
	if err != nil || !slices.Equal(got, []string{"demo", "recall:keep"}) {
		t.Errorf("skills = %v, %v", got, err)
	}
	if _, err := parseSkills(strings.NewReader(`{"id":2,"error":{"code":-32600,"message":"experimental api"}}`)); err == nil || err.Error() != "experimental api" {
		t.Errorf("error answer: %v", err)
	}
	if _, err := parseSkills(strings.NewReader(`{"id":1,"result":{}}` + "\n")); err == nil {
		t.Error("a stream that ends early read as no skills")
	}
}

func TestRequests(t *testing.T) {
	msgs := requests("/home/you/src/app")
	if len(msgs) != 3 || !strings.Contains(string(msgs[0]), `"experimentalApi":true`) ||
		!strings.Contains(string(msgs[2]), `"method":"skills/list"`) || !strings.Contains(string(msgs[2]), `"cwds":["/home/you/src/app"]`) {
		t.Errorf("requests %s", msgs)
	}
}

// The inventory never needs a real codex: a missing binary is an error.
func TestInventoryMissingCLI(t *testing.T) {
	old := cli
	cli = filepath.Join(t.TempDir(), "codex")
	t.Cleanup(func() { cli = old })
	if _, err := (&adapter{}).Inventory(context.Background(), t.TempDir()); err == nil {
		t.Error("Inventory with no CLI succeeded")
	}
}

// A plugin's skill reads as <plugin>:<skill>, the name the inventory
// reports, so the two count as one skill.
func TestSkillRead(t *testing.T) {
	for _, tc := range []struct{ command, name, dir string }{
		{"cat /home/you/.codex/skills/demo/SKILL.md", "demo", "/home/you/.codex/skills/demo"},
		{"sed -n '1,200p' /home/you/.codex/plugins/cache/recall/recall/0.5.0/skills/keep/SKILL.md", "recall:keep",
			"/home/you/.codex/plugins/cache/recall/recall/0.5.0/skills/keep"},
		{"cat /home/you/.agents/skills/notes/SKILL.md | head", "notes", "/home/you/.agents/skills/notes"},
	} {
		name, dir, ok := skillRead(tc.command)
		if !ok || name != tc.name || dir != tc.dir {
			t.Errorf("skillRead(%q) = %q, %q, %v", tc.command, name, dir, ok)
		}
	}
	if _, _, ok := skillRead("cat README.md"); ok {
		t.Error("a non-skill read as a skill")
	}
}
