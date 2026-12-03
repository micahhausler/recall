// Package codex runs prompts through OpenAI's Codex CLI headless (`codex
// exec --json`), as a Runner; it has no Editor.
//
// Codex has no flag that removes every tool, so a run is confined three
// ways: the read-only sandbox (no writes, no network), each feature in
// offFeatures that `codex features list` names turned off (the shell tool,
// hooks, apps, plugins, multi_agent, the browser, computer use, image
// generation, and memories), and each MCP server `codex mcp list` names
// turned off for the run. A run whose feature or server list can't be read,
// or whose features don't include shell_tool at a stage other than removed,
// fails rather than run with those on. Its apply_patch tool, which the
// sandbox refuses, stays listed.
//
// Runner is a model.Runner but not an Editor: a writable sandbox also hands
// the model a shell that reads the whole disk, which is wider than apply's
// worktrees. Apply runs it with no Editor instead, and the binary writes
// the files its answer returns.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/model"
)

// New is a Runner with the default command.
func New() model.Runner { return &Runner{} }

// Runner runs `codex exec --json --ephemeral` with the input on stdin, from
// an empty scratch dir. --ephemeral writes no rollout file, and
// history.persistence="none" keeps the prompt out of history.jsonl, so the
// run never comes back as a transcript; turning hooks off keeps the
// owner's session hooks from adding context.
type Runner struct {
	// Command is the Codex CLI binary, default config.DefaultCLI's.
	Command string

	mu           sync.Mutex
	listed       bool
	off, servers []string
}

func (c *Runner) command() string {
	if c.Command == "" {
		return config.DefaultCLI(config.HarnessCodex)
	}
	return c.Command
}

// Check refuses an effort level the runner doesn't pass to codex.
func (c *Runner) Check(call model.Call) error {
	return model.ValidEffort(config.HarnessCodex, call.Effort)
}

// offFeatures are the Codex features a run turns off. Codex refuses an
// unknown name, so a run passes only the ones its features list names.
var offFeatures = []string{"shell_tool", "hooks", "apps", "plugins", "multi_agent",
	"browser_use", "computer_use", "image_generation", "memories"}

// requiredOff is the feature a run won't go without turning off.
const requiredOff = "shell_tool"

// disabled is --disable for each name.
func disabled(names ...string) []string {
	var a []string
	for _, n := range names {
		a = append(a, "--disable", n)
	}
	return a
}

// args are the flags one run passes, before the trailing "-" that reads
// the prompt from stdin. The owner's config.toml still loads: it may name
// the provider and auth their Codex needs.
func args(call model.Call, off, servers []string) []string {
	a := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--ignore-rules", "--color", "never",
		"-s", "read-only"}
	a = append(a, disabled(off...)...)
	a = append(a, "-c", `history.persistence="none"`)
	if off := serversOff(servers); off != "" {
		a = append(a, "-c", off)
	}
	if call.Model != "" && call.Model != "auto" {
		a = append(a, "-m", call.Model)
	}
	if call.Effort != "" {
		a = append(a, "-c", fmt.Sprintf("model_reasoning_effort=%q", call.Effort))
	}
	return append(a, "-")
}

// Run sends input to call's model; an empty model or "auto" lets Codex
// choose.
func (c *Runner) Run(ctx context.Context, call model.Call, input string) (string, model.Usage, error) {
	if err := c.Check(call); err != nil {
		return "", model.Usage{}, err
	}
	dir, cleanup, err := model.ScratchDir()
	if err != nil {
		return "", model.Usage{}, err
	}
	defer cleanup()
	command := c.command()
	off, servers, err := c.lists(ctx, command)
	if err != nil {
		return "", model.Usage{}, err
	}
	stdout, stderr, runErr := model.Cmd{Command: command, Args: args(call, off, servers), Dir: dir, Input: input}.Run(ctx)
	return parseStream(stdout).result(command, stderr, runErr)
}

// lists reads the features to turn off and the MCP servers once per
// Runner, from their own scratch dir; a failure is asked again next run.
func (c *Runner) lists(ctx context.Context, command string) (off, servers []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listed {
		return c.off, c.servers, nil
	}
	dir, cleanup, err := model.ScratchDir()
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()
	if off, err = knownOff(ctx, command, dir); err != nil {
		return nil, nil, fmt.Errorf("%s features list: %w", command, err)
	}
	if servers, err = mcpServers(ctx, command, dir, off); err != nil {
		return nil, nil, fmt.Errorf("%s mcp list: %w", command, err)
	}
	c.listed, c.off, c.servers = true, off, servers
	return off, servers, nil
}

// listWait bounds one listing call.
const listWait = 30 * time.Second

// list runs one of codex's listing commands in dir.
func list(ctx context.Context, command, dir string, a ...string) ([]byte, error) {
	out, stderr, err := model.Cmd{Command: command, Args: a, Dir: dir, Timeout: listWait}.Run(ctx)
	if err != nil {
		if stderr != "" {
			return nil, errors.New(stderr)
		}
		return nil, err
	}
	return out, nil
}

// knownOff is offFeatures less the ones this codex's features list doesn't
// name, as "<name> <stage> <state>" lines.
func knownOff(ctx context.Context, command, dir string) ([]string, error) {
	out, err := list(ctx, command, dir, "features", "list")
	if err != nil {
		return nil, err
	}
	known, removed := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			known[f[0]] = true
			removed[f[0]] = len(f) > 1 && f[1] == "removed"
		}
	}
	// A removed flag no longer turns its tool off.
	if !known[requiredOff] || removed[requiredOff] {
		return nil, fmt.Errorf("no %s feature to turn off", requiredOff)
	}
	var off []string
	for _, name := range offFeatures {
		if known[name] {
			off = append(off, name)
		}
	}
	return off, nil
}

// mcpServers names the MCP servers Codex would start in dir with the run's
// features off: a plugin's server isn't in config.toml, so naming it in -c
// breaks the config.
func mcpServers(ctx context.Context, command, dir string, off []string) ([]string, error) {
	a := []string{"mcp", "list", "--json"}
	if slices.Contains(off, "plugins") {
		a = append(a, disabled("plugins")...)
	}
	out, err := list(ctx, command, dir, a...)
	if err != nil {
		return nil, err
	}
	var servers []struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.Unmarshal(out, &servers); err != nil {
		return nil, fmt.Errorf("unreadable server list: %w", err)
	}
	var names []string
	for _, s := range servers {
		if s.Enabled {
			names = append(names, s.Name)
		}
	}
	return names, nil
}

// serversOff is the -c value that turns servers off: one inline table,
// which Codex merges into mcp_servers. A dotted -c path can't name a
// server whose name holds a dot.
func serversOff(servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	parts := make([]string, len(servers))
	for i, name := range servers {
		key, _ := json.Marshal(name)
		parts[i] = string(key) + "={enabled=false}"
	}
	return "mcp_servers={" + strings.Join(parts, ",") + "}"
}

// stream is what a --json run reported.
type stream struct {
	answer   string
	usage    model.Usage
	finished bool
	// failure is turn.failed's message; errMessage is the last error
	// event's, which a later turn.completed clears, since Codex reports a
	// reconnect as an error and carries on.
	failure, errMessage string
}

type event struct {
	Type string `json:"type"`
	Item struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
	Message string `json:"message"`
}

func parseStream(stdout []byte) *stream {
	res := &stream{}
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 1024*1024), 64*1024*1024)
	for sc.Scan() {
		var ev event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "item.completed":
			if ev.Item.Type == "agent_message" {
				res.answer = ev.Item.Text
			}
		case "turn.completed":
			// Cached input is part of input_tokens, and reasoning of
			// output_tokens.
			res.finished, res.errMessage = true, ""
			res.usage = model.Usage{InputTokens: ev.Usage.InputTokens, OutputTokens: ev.Usage.OutputTokens}
		case "turn.failed":
			res.failure = ev.Error.Message
		case "error":
			res.errMessage = ev.Message
		}
	}
	return res
}

// policyCodes name a failure the model's safeguards caused.
var policyCodes = []string{"content_filter", "cyber_policy", "bio_policy", "policy_violation", "invalid_prompt", "usage policy"}

func refused(text string) bool {
	lower := strings.ToLower(text)
	for _, code := range policyCodes {
		if strings.Contains(lower, code) {
			return true
		}
	}
	return false
}

func (r *stream) result(command, stderr string, runErr error) (string, model.Usage, error) {
	name := command + " exec"
	failure := r.failure
	if failure == "" {
		failure = r.errMessage
	}
	if failure != "" && refused(failure) {
		return "", r.usage, fmt.Errorf("%s: %w: %s", name, model.ErrRefusal, failure)
	}
	if failure != "" || runErr != nil || !r.finished {
		detail := failure
		if detail == "" {
			detail = stderr
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		if detail == "" {
			detail = "no turn.completed event"
		}
		return "", r.usage, errors.New(name + ": " + detail)
	}
	return r.answer, r.usage, nil
}
