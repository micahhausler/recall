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

// allFeatures is `codex features list` naming every feature a run turns
// off, among others.
const allFeatures = `apps                                     stable             true
browser_use                              stable             true
code_mode                                under development  false
computer_use                             stable             true
hooks                                    stable             true
image_generation                         stable             true
memories                                 stable             false
multi_agent                              stable             true
plugins                                  stable             true
shell_tool                               stable             true
`

// fakeCodex is fakeCodexWith every feature listed.
func fakeCodex(t *testing.T, servers string) (script, rec string) {
	t.Helper()
	return fakeCodexWith(t, allFeatures, servers)
}

// fakeCodexWith writes a script standing in for codex: `features list`
// prints features, or fails when features is empty; `mcp list` records its
// argv and prints servers, or fails when servers is empty; exec records its
// argv, stdin, working directory, and RECALL_HOOK, then prints the live
// stream.
func fakeCodexWith(t *testing.T, features, servers string) (script, rec string) {
	t.Helper()
	bin := t.TempDir()
	script, rec = filepath.Join(bin, "codex"), filepath.Join(bin, "rec")
	feats := "echo 'unrecognized subcommand' >&2; exit 2"
	if features != "" {
		feats = "cat <<'FEATURES'\n" + features + "FEATURES\nexit 0"
	}
	list := "echo 'config.toml: invalid transport' >&2; exit 1"
	if servers != "" {
		list = "cat <<'LIST'\n" + servers + "\nLIST\nexit 0"
	}
	body := `#!/bin/sh
case "$1 $2" in "features list"|"mcp list") echo "$1 $2" >> ` + rec + `.count ;; esac
if [ "$1 $2" = "features list" ]; then
` + feats + `
fi
if [ "$1 $2" = "mcp list" ]; then
for a in "$@"; do printf '%s\n' "$a"; done > ` + rec + `.list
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
		"-s", "read-only", "--disable", "shell_tool", "--disable", "hooks", "--disable", "apps", "--disable", "plugins",
		"--disable", "multi_agent", "--disable", "browser_use", "--disable", "computer_use",
		"--disable", "image_generation", "--disable", "memories",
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
		if got := read(t, rec+".list"); got != "mcp\nlist\n--json\n--disable\nplugins\n" {
			t.Errorf("mcp list args = %q", got)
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

// A plugin's MCP server isn't in config.toml, and naming it in -c makes
// Codex refuse its config, so the list runs with plugins off, as exec does.
func TestRunSkipsPluginServers(t *testing.T) {
	bin := t.TempDir()
	script, rec := filepath.Join(bin, "codex"), filepath.Join(bin, "rec")
	body := `#!/bin/sh
if [ "$1 $2" = "features list" ]; then
cat <<'FEATURES'
` + allFeatures + `FEATURES
exit 0
fi
if [ "$1 $2" = "mcp list" ]; then
case " $* " in
*" --disable plugins "*) echo '[{"name":"demo","enabled":true}]' ;;
*) echo '[{"name":"demo","enabled":true},{"name":"plugin-server","enabled":true}]' ;;
esac
exit 0
fi
for a in "$@"; do printf '%s\n' "$a"; done > ` + rec + `.args
cat >/dev/null
cat <<'OUT'
` + liveStream + `OUT
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&Runner{Command: script}).Run(context.Background(), model.Call{}, "x"); err != nil {
		t.Fatal(err)
	}
	args := read(t, rec+".args")
	if !strings.Contains(args, `mcp_servers={"demo"={enabled=false}}`) || strings.Contains(args, "plugin-server") ||
		!strings.Contains(args, "--disable\nplugins\n") {
		t.Errorf("args:\n%s", args)
	}
}

// Codex refuses a feature it doesn't know, so a run turns off only the
// ones its features list names, in exec and in mcp list.
func TestRunDisablesOnlyListedFeatures(t *testing.T) {
	var features []string
	for _, l := range strings.SplitAfter(allFeatures, "\n") {
		if !strings.HasPrefix(l, "plugins ") && !strings.HasPrefix(l, "memories ") {
			features = append(features, l)
		}
	}
	script, rec := fakeCodexWith(t, strings.Join(features, ""), noServers)
	if _, _, err := (&Runner{Command: script}).Run(context.Background(), model.Call{}, "x"); err != nil {
		t.Fatal(err)
	}
	args := read(t, rec+".args")
	for _, name := range []string{"plugins", "memories"} {
		if strings.Contains(args, "--disable\n"+name+"\n") {
			t.Errorf("args turn off unlisted %s:\n%s", name, args)
		}
	}
	for _, name := range []string{"shell_tool", "hooks", "apps", "multi_agent", "browser_use", "computer_use", "image_generation"} {
		if !strings.Contains(args, "--disable\n"+name+"\n") {
			t.Errorf("args leave %s on:\n%s", name, args)
		}
	}
	if got := read(t, rec+".list"); got != "mcp\nlist\n--json\n" {
		t.Errorf("mcp list args = %q", got)
	}
}

// A feature list that can't be read, or that has no shell_tool to turn
// off, or lists it as removed, fails the run before codex exec runs.
func TestRunFailsWithoutFeatureList(t *testing.T) {
	noShell := strings.ReplaceAll(allFeatures, "shell_tool ", "shell_other ")
	removed := strings.ReplaceAll(allFeatures, "shell_tool                               stable             true",
		"shell_tool                               removed            false")
	if removed == allFeatures {
		t.Fatal("fixture has no shell_tool line to mark removed")
	}
	for _, features := range []string{"", noShell, removed} {
		script, rec := fakeCodexWith(t, features, noServers)
		_, _, err := (&Runner{Command: script}).Run(context.Background(), model.Call{}, "x")
		if err == nil || !strings.Contains(err.Error(), "features list") {
			t.Errorf("features %q: err = %v", features, err)
		}
		if _, statErr := os.Stat(rec + ".args"); !os.IsNotExist(statErr) {
			t.Errorf("features %q: codex exec ran", features)
		}
	}
}

func TestRunListsOnce(t *testing.T) {
	script, rec := fakeCodex(t, "[]")
	r := &Runner{Command: script}
	for range 2 {
		if _, _, err := r.Run(context.Background(), model.Call{}, "x"); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(rec + ".count")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != "features list\nmcp list\n" {
		t.Errorf("listing calls:\n%s", got)
	}
}
