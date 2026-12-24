// Package agy runs prompts through Google Antigravity CLI headless
// (`agy --input-format stream-json --output-format stream-json`), as a Runner;
// it has no Editor.
package agy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/model"
)

// New is a Runner with the default command and brain directory.
func New() model.Runner { return &Runner{} }

// Runner runs Antigravity CLI headless from an empty scratch directory holding
// a restricted custom agent (tools: [], inheritMcp: false,
// excludeDefaultComponents: true), paired with strict deny settings across all
// permission namespaces. Each run deletes its own conversation and brain
// directory on return.
type Runner struct {
	// Command is the agy binary, default config.DefaultCLI's.
	Command string
	// BrainDir is where agy saves brain directories, default ~/.gemini/antigravity-cli/brain.
	BrainDir string
	// Log is where cleanup and leak diagnostics are written, default os.Stderr.
	Log io.Writer

	cleanTimeout time.Duration
}

func (a *Runner) command() string {
	if a.Command == "" {
		return config.DefaultCLI(config.HarnessAgy)
	}
	return a.Command
}

func (a *Runner) brainDir() string {
	if a.BrainDir != "" {
		return a.BrainDir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return config.DefaultSource(config.HarnessAgy, home)
}

func (a *Runner) log() io.Writer {
	if a.Log != nil {
		return a.Log
	}
	return os.Stderr
}

const agentName = "recall-headless"

const agentConfig = `---
name: recall-headless
description: recall headless model calls
tools: []
inheritMcp: false
excludeDefaultComponents: true
mainAgent: true
subagent: false
commandExecutionPolicy: off
---

Answer the prompt directly and accurately.
`

const strictSettings = `{"agentMode":"","toolPermission":"strict","allowNonWorkspaceAccess":false,"enableTerminalSandbox":true,"permissions":{"deny":["read_file(*)","write_file(*)","command(*)","unsandboxed(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)"]}}`

const deleteWait = 15 * time.Second

// Check refuses an effort level agy doesn't take.
func (a *Runner) Check(call model.Call) error {
	return model.ValidEffort(config.HarnessAgy, call.Effort)
}

// Run sends input to call's model; an empty model or "auto" omits --model so
// agy uses its configured default.
func (a *Runner) Run(ctx context.Context, call model.Call, input string) (string, model.Usage, error) {
	if err := a.Check(call); err != nil {
		return "", model.Usage{}, err
	}
	command := a.command()
	dir, cleanup, err := model.ScratchDir()
	if err != nil {
		return "", model.Usage{}, err
	}
	defer cleanup()
	agentsDir := filepath.Join(dir, ".agents", "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		return "", model.Usage{}, err
	}
	if err := os.WriteFile(filepath.Join(agentsDir, agentName+".md"), []byte(agentConfig), 0o644); err != nil {
		return "", model.Usage{}, err
	}
	args := []string{
		"--no-server",
		"--disable-slash-commands",
		"--agent", agentName,
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--settings", strictSettings,
	}
	if call.Model != "" && call.Model != "auto" {
		args = append(args, "--model", call.Model)
	}
	if call.Effort != "" {
		args = append(args, "--effort", call.Effort)
	}
	stdinLine, err := encodeUserMessage(input)
	if err != nil {
		return "", model.Usage{}, err
	}
	var res *stream
	defer func() { a.deleteOwnSession(ctx, command, res) }()
	stdout, stderr, runErr := model.Cmd{Command: command, Args: args, Dir: dir, Input: stdinLine}.Run(ctx)
	res = parseStream(stdout)
	return res.result(command, stderr, runErr)
}

func encodeUserMessage(input string) (string, error) {
	msg := struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}{Event: "user"}
	msg.Message.Content = input
	b, err := json.Marshal(msg)
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func safeSessionID(id string) bool {
	return uuidRE.MatchString(id)
}

func (a *Runner) cleanupTimeout() time.Duration {
	if a.cleanTimeout > 0 {
		return a.cleanTimeout
	}
	return deleteWait
}

// deleteOwnSession removes only the exact conversation_id emitted by this run.
func (a *Runner) deleteOwnSession(ctx context.Context, command string, res *stream) {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupTimeout())
	defer cancel()
	if res == nil || res.conversationID == "" {
		if res != nil && res.finished {
			return
		}
		fmt.Fprintf(a.log(), "recall: %s run ended without naming its conversation; one may be leaked under %s\n",
			command, a.brainDir())
		return
	}
	if !safeSessionID(res.conversationID) {
		fmt.Fprintf(a.log(), "recall: %s run returned unsafe conversation id %q; skipping cleanup\n",
			command, res.conversationID)
		return
	}
	del := exec.CommandContext(cleanCtx, command, "conversations", "clean", "--yes", res.conversationID)
	var out, errOut bytes.Buffer
	del.Stdout = &out
	del.Stderr = &errOut
	if err := model.Contain(del).Run(); err != nil {
		if cleanCtx.Err() != nil {
			err = cleanCtx.Err()
		}
		detail := cmp.Or(strings.TrimSpace(errOut.String()), strings.TrimSpace(out.String()))
		if detail != "" {
			fmt.Fprintf(a.log(), "recall: %s cleanup failed for %s: %v (%s)\n", command, res.conversationID, err, detail)
		} else {
			fmt.Fprintf(a.log(), "recall: %s cleanup failed for %s: %v\n", command, res.conversationID, err)
		}
	}
	if dir := a.brainDir(); dir != "" {
		if err := os.RemoveAll(filepath.Join(dir, res.conversationID)); err != nil {
			fmt.Fprintf(a.log(), "recall: %s brain cleanup failed for %s: %v\n", command, res.conversationID, err)
		}
	}
}

type stream struct {
	conversationID  string
	modelID         string
	finished        bool
	status          string
	response        string
	errMessage      string
	finishedReason  string
	chunks          strings.Builder
	inputTokens     int
	cacheReadTokens int
	outputTokens    int
}

type streamUsage struct {
	InputTokens     int `json:"input_tokens"`
	CacheReadTokens int `json:"cache_read_tokens"`
	OutputTokens    int `json:"output_tokens"`
}

type streamEvent struct {
	Event          string       `json:"event"`
	Type           string       `json:"type"`
	ConversationID string       `json:"conversation_id"`
	Status         string       `json:"status"`
	Response       string       `json:"response"`
	Error          string       `json:"error"`
	FinishedReason string       `json:"finished_reason"`
	StepType       string       `json:"step_type"`
	TextDelta      string       `json:"text_delta"`
	Usage          *streamUsage `json:"usage"`
	Init           *struct {
		Model string `json:"model"`
	} `json:"init"`
	StepUpdate *struct {
		ConversationID string `json:"conversation_id"`
		StepType       string `json:"step_type"`
		TextDelta      string `json:"text_delta"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string       `json:"conversation_id"`
		Status         string       `json:"status"`
		Response       string       `json:"response"`
		Error          string       `json:"error"`
		FinishedReason string       `json:"finished_reason"`
		Usage          *streamUsage `json:"usage"`
	} `json:"result"`
}

func parseStream(stdout []byte) *stream {
	res := &stream{}
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 1024*1024), 64*1024*1024)
	for sc.Scan() {
		var ev streamEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.ConversationID != "" {
			res.conversationID = ev.ConversationID
		}
		kind := cmp.Or(ev.Event, ev.Type)
		switch kind {
		case "init":
			if ev.Init != nil && ev.Init.Model != "" {
				res.modelID = ev.Init.Model
			}
		case "step_update":
			stepType, delta := ev.StepType, ev.TextDelta
			if ev.StepUpdate != nil {
				if ev.StepUpdate.ConversationID != "" {
					res.conversationID = ev.StepUpdate.ConversationID
				}
				stepType = cmp.Or(ev.StepUpdate.StepType, stepType)
				delta = cmp.Or(ev.StepUpdate.TextDelta, delta)
			}
			if stepType == "agent_response" && delta != "" {
				res.chunks.WriteString(delta)
			}
		case "result":
			res.finished = true
			res.status = ev.Status
			res.response = ev.Response
			res.errMessage = ev.Error
			res.finishedReason = ev.FinishedReason
			usage := ev.Usage
			if ev.Result != nil {
				if ev.Result.ConversationID != "" {
					res.conversationID = ev.Result.ConversationID
				}
				res.status = cmp.Or(ev.Result.Status, res.status)
				res.response = cmp.Or(ev.Result.Response, res.response)
				res.errMessage = cmp.Or(ev.Result.Error, res.errMessage)
				res.finishedReason = cmp.Or(ev.Result.FinishedReason, res.finishedReason)
				if ev.Result.Usage != nil {
					usage = ev.Result.Usage
				}
			}
			if usage != nil {
				res.inputTokens = usage.InputTokens
				res.cacheReadTokens = usage.CacheReadTokens
				res.outputTokens = usage.OutputTokens
			}
		}
	}
	return res
}

var (
	refusalErrorCodes  = []string{"content_filter", "prohibited_content", "policy_violation", "recitation"}
	refusalReasonCodes = []string{"safety", "refusal", "prohibited", "policy_violation", "content_filter", "recitation", "blocked"}
)

func matchesAny(text string, codes []string) bool {
	lower := strings.ToLower(text)
	for _, code := range codes {
		if strings.Contains(lower, code) {
			return true
		}
	}
	return false
}

func isRefusalError(text string) bool  { return matchesAny(text, refusalErrorCodes) }
func isRefusalReason(text string) bool { return matchesAny(text, refusalReasonCodes) }

func (r *stream) result(command, stderr string, runErr error) (string, model.Usage, error) {
	usage := model.Usage{
		InputTokens:  r.inputTokens + r.cacheReadTokens,
		OutputTokens: r.outputTokens,
		ModelID:      r.modelID,
	}
	if isRefusalError(r.errMessage) || isRefusalReason(r.finishedReason) {
		detail := cmp.Or(r.errMessage, r.finishedReason)
		return "", usage, fmt.Errorf("%s: %w: %s", command, model.ErrRefusal, detail)
	}
	if !r.finished || r.status != "SUCCESS" || r.errMessage != "" || runErr != nil {
		detail := cmp.Or(r.errMessage, stderr)
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		if detail == "" && r.status != "" && r.status != "SUCCESS" {
			detail = r.status
		}
		if detail == "" {
			detail = "no result event"
		}
		return "", usage, fmt.Errorf("%s: %s", command, detail)
	}
	text := r.response
	if text == "" {
		text = r.chunks.String()
	}
	return text, usage, nil
}
