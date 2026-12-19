package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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
// from the response items, a shell call's input is its command line, a
// nonzero exit, a signal, or a timeout fails the result, and Codex's own tagged
// user messages aren't prompts.
func TestLegacy(t *testing.T) {
	const m = "gpt-example-1"
	call := func(tool, in string) ev { return ev{kind: events.ToolCall, tool: tool, input: in, model: m, cwd: app} }
	result := func(tool, in, ok, text string) ev {
		return ev{kind: events.ToolResult, tool: tool, input: in, ok: ok, text: text, cwd: app}
	}
	check(t, "legacy", read(t, "legacy.jsonl"), []ev{
		{kind: events.UserPrompt, text: "List the files, then check the build.", cwd: app},
		call("shell", "ls -la"),
		result("shell", "ls -la", "true", "main.go\nbar.go\n"),
		call("shell", "go build ./..."),
		result("shell", "go build ./...", "false", "Exit code 1\n./main.go:3:2: undefined: foo\n"),
		call("exec_command", "cat NOTES.md"),
		result("exec_command", "cat NOTES.md", "false", "Exit code 1\ncat: NOTES.md: No such file or directory\n"),
		call("shell_command", "go test ./..."),
		result("shell_command", "go test ./...", "true", "ok  \texample.com/you/app\t0.1s\n"),
		call("shell_command", "go vet ./..."),
		result("shell_command", "go vet ./...", "false", "Exit code 2\nvet: main.go:3:2: undefined: foo\n"),
		{kind: events.UserPrompt, text: "<div> doesn't render in the preview.", cwd: app},
		{kind: events.AssistantText, text: "The build fails in main.go.", model: m, cwd: app},
	})
}

// In code mode a call made directly, not through exec, is still a tool
// event, and a script that fails outside its tools is a failed exec; an
// attached image drops out of the prompt.
func TestCodeMode(t *testing.T) {
	const m = "gpt-example-1"
	script := "const r = await tools.view(missing);"
	check(t, "codemode", read(t, "codemode.jsonl"), []ev{
		{kind: events.UserPrompt, text: "Why is the button cut off?", cwd: app},
		{kind: events.ToolCall, tool: "exec_command", input: "npm run build", model: m, cwd: app},
		{kind: events.ToolResult, tool: "exec_command", input: "npm run build", ok: "true", text: "built\n", cwd: app},
		{kind: events.ToolCall, tool: "wait", input: `{"cell_id":"3","max_tokens":3500,"yield_time_ms":1000}`, model: m, cwd: app},
		{kind: events.ToolResult, tool: "wait", input: `{"cell_id":"3","max_tokens":3500,"yield_time_ms":1000}`, ok: "true", text: "Script completed\nexit 0", cwd: app},
		{kind: events.ToolResult, tool: "exec", input: script, ok: "false", text: "ReferenceError: missing is not defined", cwd: app},
		{kind: events.AssistantText, text: "The build passes; the button needs a wider container.", model: m, cwd: app},
	})
}

// A direct call whose tool the item records cover is counted once, from
// its record; a direct call to a tool they don't cover still counts.
func TestDirectCalls(t *testing.T) {
	const m = "gpt-example-1"
	const image = `{"path":"/home/you/src/app/shot.png"}`
	check(t, "direct", read(t, "direct.jsonl"), []ev{
		{kind: events.UserPrompt, text: "Run the tests and look at the screenshot.", cwd: app},
		{kind: events.ToolCall, tool: "exec_command", input: "go test ./...", model: m, cwd: app},
		{kind: events.ToolResult, tool: "exec_command", input: "go test ./...", ok: "false", text: "Exit code 1\n--- FAIL: TestMain\n", cwd: app},
		{kind: events.ToolCall, tool: "view_image", input: image, model: m, cwd: app},
		{kind: events.ToolResult, tool: "view_image", input: image, ok: "true", text: "attached image", cwd: app},
		{kind: events.AssistantText, text: "TestMain fails; the screenshot shows the clipped button.", model: m, cwd: app},
	})
}

// A direct call with no record of its own, such as one declined before it
// ran, still counts in a rollout whose records cover its tool, and doesn't
// take the record of a retry of the same command. A record whose command
// line differs from its call's still stands for it, and one that lands
// after a still-running call's output stands for that call.
func TestDirectCallWithoutRecord(t *testing.T) {
	const m = "gpt-example-1"
	call := func(in string) ev {
		return ev{kind: events.ToolCall, tool: "exec_command", input: in, model: m, cwd: app}
	}
	result := func(in, text string) ev {
		return ev{kind: events.ToolResult, tool: "exec_command", input: in, ok: "true", text: text, cwd: app}
	}
	check(t, "declined", read(t, "declined.jsonl"), []ev{
		{kind: events.UserPrompt, text: "Clean the build, run the tests, and start the dev server.", cwd: app},
		call("rm -rf build"),
		result("rm -rf build", "rejected by user"),
		call("rm -rf build"),
		result("rm -rf build", ""),
		call("go test ./..."),
		result("go test ./...", "ok\n"),
		call("ls"),
		result("ls", "main.go\n"),
		call("git status"),
		result("git status", "clean\n"),
		call("git log -1"),
		result("git log -1", "abc123 Fix\n"),
		{kind: events.ToolCall, tool: "view_image", input: app + "/shot.png", model: m, cwd: app},
		{kind: events.ToolResult, tool: "view_image", input: app + "/shot.png", ok: "true", cwd: app},
		{kind: events.AssistantText, text: "I cleaned the build once you approved it, the tests pass, and the dev server is up.", model: m, cwd: app},
		call("npm run dev"),
		result("npm run dev", "listening\n"),
	})
}

// rollout parses JSONL lines as ReadSession does.
func rollout(t *testing.T, jsonl ...string) ([]line, []payload) {
	t.Helper()
	var lines []line
	var pays []payload
	for _, s := range jsonl {
		var l line
		var p payload
		if err := json.Unmarshal([]byte(s), &l); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(l.Payload, &p)
		lines, pays = append(lines, l), append(pays, p)
	}
	return lines, pays
}

// Each direct call takes at most one record, and a record at most one
// call: of the same command between the call and its first output, else of
// any command there, else, for a call still running, of the same command
// after.
func TestRecordedCalls(t *testing.T) {
	fn := func(id, tool, args string) string {
		a, _ := json.Marshal(args)
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","name":%q,"arguments":%s,"call_id":%q}}`, tool, a, id)
	}
	sh := func(id, cmd string) string { return fn(id, "exec_command", fmt.Sprintf(`{"cmd":%q}`, cmd)) }
	script := func(id string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","input":"","call_id":%q}}`, id)
	}
	out := func(id, text string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call_output","call_id":%q,"output":%q}}`, id, text)
	}
	rec := func(cmd string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc",%q],"status":"completed","exit_code":0}}}`, cmd)
	}
	const img = `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"ImageView","path":"a.png"}}}`
	const view = `{"path":"a.png"}`
	for _, tc := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"own record", []string{sh("c1", "ls"), rec("ls"), out("c1", "")}, []string{"c1"}},
		{"retry", []string{sh("c1", "ls"), out("c1", "rejected by user"), sh("c2", "ls"), rec("ls"), out("c2", "")}, []string{"c2"}},
		{"script after a decline", []string{sh("c1", "ls"), out("c1", "rejected by user"), script("c2"), rec("ls"), out("c2", "")}, nil},
		{"mismatch after a decline", []string{sh("c1", "ls "), out("c1", "rejected by user"), script("c2"), rec("ls"), out("c2", "")}, nil},
		{"two calls, one record", []string{sh("c1", "ls"), sh("c2", "ls"), rec("ls"), out("c1", ""), out("c2", "")}, []string{"c1"}},
		{"other tool before its output", []string{fn("c1", "view_image", view), out("c1", ""), fn("c2", "view_image", view), img, out("c2", "")}, []string{"c2"}},
		{"shell", []string{fn("c1", "shell", `{"command":["bash","-lc","ls"]}`), rec("ls"), out("c1", "")}, []string{"c1"}},
		{"shell_command", []string{fn("c1", "shell_command", `{"command":"ls"}`), rec("ls"), out("c1", "")}, []string{"c1"}},
		{"first output", []string{sh("c1", "ls"), out("c1", "rejected by user"), script("c2"), rec("ls"), out("c2", ""), out("c1", "")}, nil},
		{"mismatch", []string{sh("c1", "ls "), rec("ls"), out("c1", "")}, []string{"c1"}},
		{"unparsable", []string{fn("c1", "exec_command", "ls"), rec("ls"), out("c1", "")}, []string{"c1"}},
		{"same command first", []string{sh("c1", "ls "), sh("c2", "pwd"), rec("pwd"), out("c2", ""), rec("ls"), out("c1", "")}, []string{"c1", "c2"}},
		{"no output", []string{sh("c1", "ls"), rec("ls")}, []string{"c1"}},
		{"running", []string{sh("c1", "npm run dev"), out("c1", "Process running with session ID 3\nOutput:\n"), rec("npm run dev")}, []string{"c1"}},
		{"running, other command after", []string{sh("c1", "npm run dev"), out("c1", "Process running with session ID 3\nOutput:\n"), rec("ls")}, nil},
		{"decline while one runs", []string{sh("c1", "npm run dev"), out("c1", "Process running with session ID 3\nOutput:\n"), sh("c2", "rm -rf build"), rec("npm run dev"), out("c2", "rejected by user")}, []string{"c1"}},
		{"mismatch while one runs", []string{sh("c1", "npm run dev"), out("c1", "Process running with session ID 3\nOutput:\n"), sh("c2", "ls "), rec("npm run dev"), rec("ls"), out("c2", "")}, []string{"c1", "c2"}},
		{"parallel decline", []string{sh("c1", "rm -rf build"), sh("c2", "ls "), rec("ls"), out("c1", "rejected by user"), out("c2", "")}, []string{"c2"}},
		{"decline during a script", []string{script("s"), sh("c1", "rm -rf build"), rec("ls"), out("c1", "rejected by user"), out("s", "")}, nil},
		{"spaces inside", []string{sh("c1", "go  test\t./..."), rec("go test ./..."), out("c1", "")}, []string{"c1"}},
		{"exited, same command after", []string{sh("c1", "npm run dev"), out("c1", "Process exited with code 0\nOutput:\n"), rec("npm run dev")}, nil},
	} {
		got := slices.Sorted(maps.Keys(recordedCalls(rollout(t, tc.lines...))))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: recorded = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// How a command ended comes from the JSON or the header of a string or
// list output, never from its body; a failed script drops its header. Only
// a shell tool's first line stands in for a missing header.
func TestOutputText(t *testing.T) {
	list := func(items ...string) string {
		var parts []string
		for _, it := range items {
			b, _ := json.Marshal(map[string]string{"type": "input_text", "text": it})
			parts = append(parts, string(b))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	str := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	for _, tc := range []struct {
		name, raw, text string
		ok              bool
		notShell        bool
	}{
		{"json exit 0", str(`{"output":"ok\n","metadata":{"exit_code":0}}`), "ok\n", true, false},
		{"json exit 1", str(`{"output":"boom\n","metadata":{"exit_code":1}}`), "Exit code 1\nboom\n", false, false},
		{"header exit 2", str("Exit code: 2\nWall time: 0.1 seconds\nOutput:\nboom\n"), "Exit code 2\nboom\n", false, false},
		{"lowercase exit code", str("exit code: 3\nwall time: 0.1 seconds\nOutput:\nboom\n"), "Exit code 3\nboom\n", false, false},
		{"list exit 1", list("Chunk ID: a\nWall time: 0.1 seconds\nProcess exited with code 1\nOutput:\n", "boom\n"), "Exit code 1\nboom\n", false, false},
		{"list exit 0", list("Process exited with code 0\nOutput:\nfine\n"), "fine\n", true, false},
		{"signal", str("Wall time: 0.1 seconds\nProcess killed by signal 9\nOutput:\npartial\n"), "Killed by signal 9\npartial\n", false, false},
		{"signal, no Output line", str("terminated by signal 15"), "Killed by signal 15\n", false, false},
		{"timeout", str("command timed out after 10000 milliseconds\npartial\n"), "command timed out after 10000 milliseconds\npartial\n", false, false},
		{"exit code in body only", str("Exit code: 0\nOutput:\nExit code: 1\nkilled by signal 9\n"), "Exit code: 1\nkilled by signal 9\n", true, false},
		{"no header", str("ok\nExit code: 1\n"), "ok\nExit code: 1\n", true, false},
		{"script failed", list("Script failed\nWall time 0.1 seconds\nOutput:\n", "ReferenceError: x"), "ReferenceError: x", false, false},
		{"script failed, string", str("Script failed\nWall time 2.4 seconds\nOutput:\nTypeError: y\n"), "TypeError: y\n", false, false},
		{"script failed, no output", str("Script failed\nWall time 0.1 seconds\nOutput:\n"), "Script failed", false, false},
		{"script completed", list("Script completed\nexit 0"), "Script completed\nexit 0", true, true},
		{"other tool, timed out first line", str("Timed out waiting for the lock, retried, done"), "Timed out waiting for the lock, retried, done", true, true},
		{"other tool, exit code first line", list("exit code 1\nmeans the lock was busy"), "exit code 1\nmeans the lock was busy", true, true},
		{"other tool, header", str("Exit code: 1\nOutput:\nboom\n"), "Exit code 1\nboom\n", false, true},
	} {
		text, ok := outputText(json.RawMessage(tc.raw), !tc.notShell)
		if text != tc.text || ok != tc.ok {
			t.Errorf("%s: outputText = %q, %v; want %q, %v", tc.name, text, ok, tc.text, tc.ok)
		}
	}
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

// The first command that reads a skill's SKILL.md invokes it, after its
// tool call; later reads and an edit stay tool calls.
func TestSkill(t *testing.T) {
	evs := read(t, "skill.jsonl")
	var kinds []events.Kind
	for _, e := range evs {
		if e.Kind != events.ToolResult {
			kinds = append(kinds, e.Kind)
		}
	}
	want := []events.Kind{events.UserPrompt, events.ToolCall, events.SkillInvoked, events.ToolCall, events.ToolCall, events.AssistantText}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	c, s := evs[1], evs[2]
	if c.Tool != "exec_command" || !strings.HasPrefix(c.Input, "sed -n") {
		t.Errorf("call event %+v", c)
	}
	if s.Skill != "demo" || s.SkillDir != "/home/you/.codex/skills/demo" || s.Tool != "exec_command" || s.Input != c.Input {
		t.Errorf("skill event %+v", s)
	}
	if evs[6].Tool != "apply_patch" {
		t.Errorf("edit event %+v", evs[6])
	}
}

// A command that reads two skills invokes both, and a skill's first read
// counts though the same command reads one already invoked.
func TestSkillsReadInOneCommand(t *testing.T) {
	const skills = "/home/you/.codex/skills/"
	var lines []string
	for _, cmd := range []string{
		"cat " + skills + "a/SKILL.md",
		"cat " + skills + "a/SKILL.md " + skills + "b/SKILL.md",
		"sed -n '1,80p' " + skills + "c/SKILL.md && sed -n '1,80p' " + skills + "d/SKILL.md",
	} {
		lines = append(lines, fmt.Sprintf(`{"timestamp":"2026-11-02T10:01:01.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc",%q],"status":"completed","aggregated_output":"","exit_code":0}}}`, cmd))
	}
	evs, err := (&adapter{}).ReadSession(strings.NewReader(strings.Join(lines, "\n")), "s", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		if e.Kind == events.SkillInvoked {
			got = append(got, e.Skill)
		}
	}
	if want := []string{"a", "b", "c", "d"}; !slices.Equal(got, want) {
		t.Errorf("skills invoked = %v, want %v", got, want)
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

// In code mode an output whose call_id names no call emits nothing.
func TestCodeModeOrphanOutput(t *testing.T) {
	lines := `{"timestamp":"2026-11-02T10:00:00.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc","ls"],"status":"completed","exit_code":0,"aggregated_output":""}}}
{"timestamp":"2026-11-02T10:00:01.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"unknown","output":"Exit code: 1\nOutput:\nboom\n"}}`
	evs, err := (&adapter{}).ReadSession(strings.NewReader(lines), "s", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Tool == "" {
			t.Errorf("event with no tool: %+v", e)
		}
	}
	if len(evs) != 2 {
		t.Errorf("events %+v", pick(evs))
	}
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
	text := func(ts ...string) []contentItem {
		var out []contentItem
		for _, s := range ts {
			out = append(out, contentItem{Type: "input_text", Text: s})
		}
		return out
	}
	image := []contentItem{{Type: "input_text", Text: `<image name=[Image #1] path="/home/you/a.png">`}, {Type: "input_image"},
		{Type: "input_text", Text: "</image>"}, {Type: "input_text", Text: "fix the layout"}}
	for _, tc := range []struct {
		name    string
		content []contentItem
		kinds   []string
		want    string
	}{
		{"typed", text("fix it"), []string{"user.text"}, "fix it"},
		{"context", text("<environment_context/>"), []string{"environments.environment_context"}, ""},
		{"image", image, []string{"user.text", "user.image", "user.text", "user.text"}, "fix the layout"},
		{"kinds off by one", append(text("fix it"), contentItem{Type: "input_image"}), []string{"user.text"}, "fix it"},
		{"tag typed with kinds", text("<skill> is broken"), []string{"user.text"}, "<skill> is broken"},
		{"no kinds, wrapper", text("<turn_aborted>"), nil, ""},
		{"no kinds, hook prompt", text("<hook_prompt>\nrun the linter\n</hook_prompt>"), nil, ""},
		{"no kinds, IDE context", text("<ide_context>\nopen: main.go\n</ide_context>"), nil, ""},
		{"no kinds, system reminder", text("<system-reminder>\nx\n</system-reminder>"), nil, ""},
		{"no kinds, bare image", text("<image>", "</image>", "fix it"), nil, "fix it"},
		{"bare image with kinds", text("<image>", "</image>", "fix it"), []string{"user.text", "user.text", "user.text"}, "fix it"},
		{"no kinds, image with attributes", text(`<image path="/home/you/a.png">`, "</image>", "fix it"), nil, "fix it"},
		{"tag typed about images", text("<image> tags break"), []string{"user.text"}, "<image> tags break"},
		{"no kinds, wrapper with attributes", text("<skill name=\"x\">\nsteps\n</skill>"), nil, ""},
		{"no kinds, AGENTS.md", text("# AGENTS.md instructions for /home/you/src/app\n\n<INSTRUCTIONS>\nx\n</INSTRUCTIONS>"), nil, ""},
		{"no kinds, tag typed", text("<div> doesn't render"), nil, "<div> doesn't render"},
		{"no kinds, image", image, nil, "fix the layout"},
		{"blank", text("  "), nil, ""},
		{"no kinds, typed", text("fix it"), nil, "fix it"},
	} {
		if got := typedPrompt(tc.content, tc.kinds); got != tc.want {
			t.Errorf("%s: typedPrompt = %q, want %q", tc.name, got, tc.want)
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
	if got, err := h.Sessions(); err != nil || len(got) != 1 || got[0].Path != rollout || got[0].ModTime.IsZero() {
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
	if err := os.WriteFile(override, []byte(" \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := h.ContextFiles(); !slices.Equal(got, []string{main}) {
		t.Errorf("blank override: %v", got)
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
{"id":2,"result":{"data":[{"cwd":"/home/you/src/app","skills":[{"name":"demo","enabled":true,"scope":"user"},{"name":"off","enabled":false,"scope":"user"},{"name":"recall:keep","enabled":true,"scope":"user"},{"name":"imagegen","enabled":true,"scope":"system"}],"errors":[]}]}}
`
	got, err := parseSkills(strings.NewReader(answer))
	if err != nil || !slices.Equal(got.Skills, []string{"demo", "recall:keep"}) {
		t.Errorf("skills = %v, %v", got.Skills, err)
	}
	// A system skill isn't the owner's, but its name stays taken.
	if !slices.Equal(got.Commands, []string{"demo", "recall:keep", "imagegen"}) {
		t.Errorf("commands = %v", got.Commands)
	}
	if _, err := parseSkills(strings.NewReader(`{"id":2,"error":{"code":-32600,"message":"experimental api"}}`)); err == nil || err.Error() != "skills/list: experimental api" {
		t.Errorf("error answer: %v", err)
	}
	if _, err := parseSkills(strings.NewReader(`{"id":1,"error":{"code":-32600,"message":"unsupported client"}}`)); err == nil || err.Error() != "initialize: unsupported client" {
		t.Errorf("initialize error answer: %v", err)
	}
	if _, err := parseSkills(strings.NewReader(`{"id":1,"result":{}}` + "\n")); err == nil || err.Error() != "no skills/list answer" {
		t.Errorf("a stream that ends after initialize: %v", err)
	}
	if _, err := parseSkills(strings.NewReader("")); err == nil || err.Error() != "no initialize answer" {
		t.Errorf("an empty stream: %v", err)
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

// fakeCLI points cli at a script that stands in for codex.
func fakeCLI(t *testing.T, script string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := cli
	cli = p
	t.Cleanup(func() { cli = old })
}

// An app server that stops answering times out, and names the request it
// was waiting on.
func TestInventoryTimeout(t *testing.T) {
	old := inventoryWait
	inventoryWait = 200 * time.Millisecond
	t.Cleanup(func() { inventoryWait = old })
	for script, want := range map[string]string{
		"exec sleep 30": "initialize",
		`echo '{"id":1,"result":{}}'; exec sleep 30`: "skills/list",
	} {
		fakeCLI(t, script)
		_, err := (&adapter{}).Inventory(context.Background(), t.TempDir())
		if err == nil || !strings.HasSuffix(err.Error(), "app-server: timed out after 200ms waiting for "+want) {
			t.Errorf("%s: err = %v", script, err)
		}
	}
}

// An error answer names the request it answers.
func TestInventoryInitializeError(t *testing.T) {
	fakeCLI(t, `echo '{"id":1,"error":{"code":-32600,"message":"unsupported client"}}'; exec sleep 30`)
	_, err := (&adapter{}).Inventory(context.Background(), t.TempDir())
	if err == nil || !strings.HasSuffix(err.Error(), "app-server: initialize: unsupported client") {
		t.Errorf("err = %v", err)
	}
}

// skillRead is the first skill a command reads.
func skillRead(command string) (name, dir string, ok bool) {
	if refs := skillReads(command); len(refs) > 0 {
		return refs[0].name, refs[0].dir, true
	}
	return "", "", false
}

// A plugin's skill reads as <plugin>:<skill>, the name the inventory
// reports, so the two count as one skill. Only a plain read of SKILL.md
// counts.
func TestSkillRead(t *testing.T) {
	for _, tc := range []struct{ command, name, dir string }{
		{"cat /home/you/.codex/skills/demo/SKILL.md", "demo", "/home/you/.codex/skills/demo"},
		{"sed -n '1,200p' /home/you/.codex/plugins/cache/recall/recall/0.5.0/skills/keep/SKILL.md", "recall:keep",
			"/home/you/.codex/plugins/cache/recall/recall/0.5.0/skills/keep"},
		{"cat /home/you/.agents/skills/notes/SKILL.md | head", "notes", "/home/you/.agents/skills/notes"},
		{"cd /home/you/src/app && head -50 skills/keep/SKILL.md 2>/dev/null", "keep", "skills/keep"},
		{"cat skills/x/SKILL.md && make deploy", "x", "skills/x"},
		{"cat $HOME/.codex/skills/demo/SKILL.md", "demo", "$HOME/.codex/skills/demo"},
		{"/bin/cat '/home/you/.codex/skills/demo/SKILL.md'", "demo", "/home/you/.codex/skills/demo"},
		{"sudo cat /home/you/.codex/skills/demo/SKILL.md", "demo", "/home/you/.codex/skills/demo"},
		{"sudo -u you cat skills/x/SKILL.md", "x", "skills/x"},
		{"(cat skills/x/SKILL.md)", "x", "skills/x"},
		{"cd app && (cat skills/x/SKILL.md; ls)", "x", "skills/x"},
		{"cat skills/x/SKILL.md 2> err.log", "x", "skills/x"},
		{"cat skills/x/SKILL.md 2>&1 | head -20", "x", "skills/x"},
		{"cat skills/x/SKILL.md >/dev/null", "x", "skills/x"},
		{"LC_ALL=C cat skills/x/SKILL.md", "x", "skills/x"},
		{"if test -f skills/x/SKILL.md; then cat skills/x/SKILL.md; fi", "x", "skills/x"},
		{"echo 'a; b' && cat skills/x/SKILL.md", "x", "skills/x"},
		{`cat "skills/my skill/SKILL.md"`, "my skill", "skills/my skill"},
		{"sed -En '1,80p' skills/x/SKILL.md", "x", "skills/x"},
		{"cat skills/x/SKILL.md # then cat skills/y/SKILL.md", "x", "skills/x"},
		{"echo a#b; cat skills/x/SKILL.md", "x", "skills/x"},
		{"cat skills/x/SKILL.md >&2", "x", "skills/x"},
		{"cat skills/x/SKILL.md >&-", "x", "skills/x"},
		{"cat \\\n  skills/x/SKILL.md", "x", "skills/x"},
		{"STAMP=`date +%s` cat skills/x/SKILL.md", "x", "skills/x"},
		{"if cat skills/x/SKILL.md; then :; fi", "x", "skills/x"},
		{"if false; then :; elif cat skills/x/SKILL.md; then :; fi", "x", "skills/x"},
		{"while cat skills/x/SKILL.md; do break; done", "x", "skills/x"},
		{"until cat skills/x/SKILL.md; do :; done", "x", "skills/x"},
		{"time cat skills/x/SKILL.md", "x", "skills/x"},
		{"command cat skills/x/SKILL.md", "x", "skills/x"},
		{"exec cat skills/x/SKILL.md", "x", "skills/x"},
		{"cat <<< hi; cat skills/x/SKILL.md", "x", "skills/x"},
		{"cat skills/x/SKILL.md <<< hi", "x", "skills/x"},
	} {
		name, dir, ok := skillRead(tc.command)
		if !ok || name != tc.name || dir != tc.dir {
			t.Errorf("skillRead(%q) = %q, %q, %v", tc.command, name, dir, ok)
		}
	}
	for _, command := range []string{
		"cat README.md",
		"git add skills/keep/SKILL.md",
		"cat > skills/x/SKILL.md <<'EOF'",
		"cat skills/x/SKILL.md > /tmp/copy.md",
		"ls skills/*/SKILL.md",
		"cat skills/*/SKILL.md",
		"cat $HOME/.codex/skills/$name/SKILL.md",
		"sed -i 's/a/b/' skills/x/SKILL.md",
		"rg name skills/x/SKILL.md",
		"echo hi >> skills/x/SKILL.md",
		`git commit -m "fix; cat /home/you/.codex/skills/demo/SKILL.md"`,
		"git commit -m 'docs && cat skills/x/SKILL.md'",
		`echo "cat skills/x/SKILL.md | head"`,
		"sed -Ei 's/a/b/' skills/x/SKILL.md",
		"sed -n -i.bak 's/a/b/p' skills/x/SKILL.md",
		"sed --in-place=.bak 's/a/b/' skills/x/SKILL.md",
		"sed 's/a/b/' -i skills/x/SKILL.md",
		"cat <<'EOF'\ncat skills/x/SKILL.md\nEOF",
		"cat skills/x/SKILL.md 1> copy.md",
		"cat skills/x/SKILL.md &> copy.md",
		"cat skills/x/SKILL.md >& copy.md",
		"cat skills/x/SKILL.md 2>&1 >copy.md",
		"# cat skills/x/SKILL.md",
		"sudo tee skills/x/SKILL.md",
		"echo hi # ; cat skills/x/SKILL.md",
		"echo hi\\; cat skills/x/SKILL.md",
		"sed -I '' 's/a/b/' skills/x/SKILL.md",
		"sed -nI.bak 's/a/b/p' skills/x/SKILL.md",
	} {
		if name, _, ok := skillRead(command); ok {
			t.Errorf("skillRead(%q) = %q", command, name)
		}
	}
}
