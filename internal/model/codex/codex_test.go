package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/model"
)

// The stream a live `codex exec --json` run printed, verbatim but for the id.
const liveStream = `{"type":"thread.started","thread_id":"00000000-0000-4000-8000-000000000001"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"ok"}}
{"type":"turn.completed","usage":{"input_tokens":12760,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":5,"reasoning_output_tokens":0}}
`

func TestStream(t *testing.T) {
	text, u, err := parseStream([]byte(liveStream)).result("codex", "", nil)
	if err != nil || text != "ok" || u != (model.Usage{InputTokens: 12760, OutputTokens: 5}) {
		t.Errorf("got %q, %+v, %v", text, u, err)
	}

	two := `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"first"}}
{"type":"item.completed","item":{"id":"item_1","type":"reasoning","text":"thinking"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"last"}}
{"type":"turn.completed","usage":{"input_tokens":20,"cached_input_tokens":10,"output_tokens":3,"reasoning_output_tokens":1}}`
	if text, u, err := parseStream([]byte(two)).result("codex", "", nil); err != nil || text != "last" || u.InputTokens != 20 || u.OutputTokens != 3 {
		t.Errorf("two messages: %q, %+v, %v", text, u, err)
	}

	// A reconnect notice is an error event the turn recovers from.
	recovered := `{"type":"error","message":"Reconnecting... 1/5"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"ok"}}
{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":1}}`
	if text, _, err := parseStream([]byte(recovered)).result("codex", "", nil); err != nil || text != "ok" {
		t.Errorf("error then completed: %q, %v", text, err)
	}
}

func TestStreamFailures(t *testing.T) {
	exit1 := errors.New("exit status 1")
	for _, tc := range []struct {
		name, out, stderr string
		runErr            error
		want              string
		refusal           bool
	}{
		{"turn.failed", `{"type":"turn.failed","error":{"message":"model overloaded"}}`, "", exit1, "codex exec: model overloaded", false},
		{"error", `{"type":"error","message":"not signed in"}`, "", exit1, "codex exec: not signed in", false},
		{"error after completed", `{"type":"turn.completed","usage":{}}` + "\n" + `{"type":"error","message":"stream closed"}`, "", nil, "codex exec: stream closed", false},
		{"turn.failed despite completed", `{"type":"turn.failed","error":{"message":"model overloaded"}}` + "\n" + `{"type":"turn.completed","usage":{}}`, "", nil, "codex exec: model overloaded", false},
		{"no turn.completed", `{"type":"turn.started"}`, "", nil, "codex exec: no turn.completed event", false},
		{"nonzero exit with stderr", "", "Unknown feature flag: shell_tool", exit1, "codex exec: Unknown feature flag: shell_tool", false},
		{"nonzero exit alone", "", "", exit1, "codex exec: exit status 1", false},
	} {
		_, _, err := parseStream([]byte(tc.out)).result("codex", tc.stderr, tc.runErr)
		if err == nil || err.Error() != tc.want || errors.Is(err, model.ErrRefusal) != tc.refusal {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	for _, code := range []string{"content_filter", "cyber_policy", "bio_policy", "policy_violation", "invalid_prompt", "violates our Usage Policy"} {
		for _, out := range []string{
			`{"type":"turn.failed","error":{"message":"request blocked: ` + code + `"}}`,
			`{"type":"error","message":"request blocked: ` + code + `"}`,
		} {
			if _, _, err := parseStream([]byte(out)).result("codex", "", errors.New("exit status 1")); !errors.Is(err, model.ErrRefusal) {
				t.Errorf("%s: err = %v, want ErrRefusal", out, err)
			}
		}
	}
}

// noServers is `codex mcp list --json` with no servers configured.
const noServers = "[]"

// fakeCodex writes a script standing in for codex: `mcp list` prints
// servers, or fails when servers is empty; exec records its argv, stdin,
// working directory, and RECALL_HOOK, then prints the live stream.
func fakeCodex(t *testing.T, servers string) (script, rec string) {
	t.Helper()
	bin := t.TempDir()
	script, rec = filepath.Join(bin, "codex"), filepath.Join(bin, "rec")
	list := "echo 'config.toml: invalid transport' >&2; exit 1"
	if servers != "" {
		list = "cat <<'LIST'\n" + servers + "\nLIST\nexit 0"
	}
	body := `#!/bin/sh
if [ "$1 $2 $3" = "mcp list --json" ]; then
` + list + `
fi
for a in "$@"; do printf '%s\n' "$a"; done > ` + rec + `.args
cat > ` + rec + `.stdin
pwd > ` + rec + `.cwd
printf '%s' "$RECALL_HOOK" > ` + rec + `.hook
cat <<'OUT'
` + liveStream + `OUT
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, rec
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRunArgs(t *testing.T) {
	base := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--ignore-rules", "--color", "never",
		"-s", "read-only", "--disable", "shell_tool", "--disable", "hooks",
		"-c", `history.persistence="none"`}
	for _, tc := range []struct {
		call model.Call
		want []string
	}{
		{model.Call{Model: "auto"}, append(append([]string{}, base...), "-")},
		{model.Call{}, append(append([]string{}, base...), "-")},
		{model.Call{Model: "gpt-example"}, append(append([]string{}, base...), "-m", "gpt-example", "-")},
		{model.Call{Model: "auto", Effort: "high"}, append(append([]string{}, base...), "-c", `model_reasoning_effort="high"`, "-")},
	} {
		script, rec := fakeCodex(t, noServers)
		text, u, err := (&Runner{Command: script}).Run(context.Background(), tc.call, "the prompt\n")
		if err != nil || text != "ok" || u.InputTokens != 12760 {
			t.Fatalf("%+v: Run = %q, %+v, %v", tc.call, text, u, err)
		}
		if got := strings.Split(strings.TrimSuffix(read(t, rec+".args"), "\n"), "\n"); strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%+v: args\n got %q\nwant %q", tc.call, got, tc.want)
		}
		if got := read(t, rec+".stdin"); got != "the prompt\n" {
			t.Errorf("stdin = %q", got)
		}
		if cwd := strings.TrimSpace(read(t, rec+".cwd")); !strings.Contains(filepath.Base(cwd), "recall-run-") {
			t.Errorf("cwd = %q, want a scratch dir", cwd)
		}
		if got := read(t, rec+".hook"); got != "1" {
			t.Errorf("RECALL_HOOK = %q", got)
		}
		for _, bad := range []string{"--dangerously", "workspace-write", "--ignore-user-config"} {
			if strings.Contains(read(t, rec+".args"), bad) {
				t.Errorf("args carry %s", bad)
			}
		}
	}

	script, rec := fakeCodex(t, noServers)
	if _, _, err := (&Runner{Command: script}).Run(context.Background(), model.Call{Effort: "ultra"}, "x"); err == nil {
		t.Error("ultra effort accepted")
	}
	if _, err := os.Stat(rec + ".args"); !os.IsNotExist(err) {
		t.Errorf("a refused effort ran codex: %v", err)
	}
}

// Every MCP server Codex would start is off for the run, in one inline
// table, since a dotted -c path can't name a server with a dot.
func TestRunTurnsMCPServersOff(t *testing.T) {
	servers := `[{"name":"demo","enabled":true,"transport":{"type":"stdio","command":"true"}},
{"name":"dotted.name","enabled":true,"transport":{"type":"stdio","command":"true"}},
{"name":"off","enabled":false,"transport":{"type":"stdio","command":"true"}},
{"name":"web","enabled":true,"transport":{"type":"streamable_http","url":"https://example.com/mcp"}}]`
	script, rec := fakeCodex(t, servers)
	if _, _, err := (&Runner{Command: script}).Run(context.Background(), model.Call{Model: "auto"}, "x"); err != nil {
		t.Fatal(err)
	}
	args := read(t, rec+".args")
	want := "-c\n" + `mcp_servers={"demo"={enabled=false},"dotted.name"={enabled=false},"web"={enabled=false}}` + "\n"
	if !strings.Contains(args, want) {
		t.Errorf("args lack %q:\n%s", want, args)
	}
}

// A server list that can't be read fails the run before codex exec runs.
func TestRunFailsWithoutServerList(t *testing.T) {
	for _, servers := range []string{"", "not json"} {
		script, rec := fakeCodex(t, servers)
		_, _, err := (&Runner{Command: script}).Run(context.Background(), model.Call{Model: "auto"}, "x")
		if err == nil || !strings.Contains(err.Error(), "mcp list") {
			t.Errorf("servers %q: err = %v", servers, err)
		}
		if _, statErr := os.Stat(rec + ".args"); !os.IsNotExist(statErr) {
			t.Errorf("servers %q: codex exec ran", servers)
		}
	}
}
