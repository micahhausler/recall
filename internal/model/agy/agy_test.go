package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/model"
)

const (
	testUUID1 = "11111111-1111-4111-8111-111111111111"
	testUUID2 = "22222222-2222-4222-8222-222222222222"
	testUUID3 = "33333333-3333-4333-8333-333333333333"
	testUUID4 = "44444444-4444-4444-8444-444444444444"
)

func fakeAgy(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestRunHappyPathAndCleanup(t *testing.T) {
	rec := t.TempDir()
	brain := t.TempDir()
	keepDir := filepath.Join(brain, "other-session")
	if err := os.MkdirAll(keepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ownDir := filepath.Join(brain, testUUID1)
	if err := os.MkdirAll(ownDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then
  printf '%s\n' "$*" > "`+rec+`/clean_args"
  exit 0
fi
printf '%s\n' "$@" > "`+rec+`/args"
printf '%s\n' "$RECALL_HOOK" > "`+rec+`/hook"
cp .agents/agents/recall-headless.md "`+rec+`/agent.md"
cat > "`+rec+`/stdin"
printf '%s\n' '{"event":"init","conversation_id":"`+testUUID1+`","init":{"model":"gemini-helium-low"}}'
printf '%s\n' '{"event":"step_update","conversation_id":"`+testUUID1+`","step_type":"agent_response","text_delta":"NONE"}'
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID1+`","status":"SUCCESS","response":"NONE\n","usage":{"input_tokens":900,"cache_read_tokens":200,"output_tokens":40}}'
`)

	var log bytes.Buffer
	r := &Runner{Command: bin, BrainDir: brain, Log: &log}
	text, usage, err := r.Run(context.Background(), model.Call{Model: "auto", Effort: "low"}, "observe this")
	if err != nil {
		t.Fatal(err)
	}
	if text != "NONE\n" {
		t.Errorf("text = %q, want %q", text, "NONE\n")
	}
	if usage.InputTokens != 1100 || usage.OutputTokens != 40 || usage.ModelID != "gemini-helium-low" {
		t.Errorf("usage = %+v", usage)
	}
	if log.Len() != 0 {
		t.Errorf("unexpected log: %s", log.String())
	}

	// Verify args omit --model for "auto" and include --effort and strict settings.
	argsBytes, err := os.ReadFile(filepath.Join(rec, "args"))
	if err != nil {
		t.Fatal(err)
	}
	argsStr := string(argsBytes)
	for _, want := range []string{"--no-server", "--disable-slash-commands", "--agent\nrecall-headless", "--input-format\nstream-json", "--output-format\nstream-json", "--settings\n" + strictSettings, "--effort\nlow"} {
		if !strings.Contains(argsStr, want) {
			t.Errorf("args miss %q:\n%s", want, argsStr)
		}
	}
	if strings.Contains(argsStr, "--model") {
		t.Errorf("auto model must omit --model:\n%s", argsStr)
	}

	// Verify hook guard, custom agent file, and NDJSON stdin.
	if hookVal, _ := os.ReadFile(filepath.Join(rec, "hook")); strings.TrimSpace(string(hookVal)) != "1" {
		t.Errorf("RECALL_HOOK = %q, want 1", string(hookVal))
	}
	if agentBytes, _ := os.ReadFile(filepath.Join(rec, "agent.md")); !strings.Contains(string(agentBytes), "excludeDefaultComponents: true") ||
		!strings.Contains(string(agentBytes), "tools: []") ||
		!strings.Contains(string(agentBytes), "inheritMcp: false") {
		t.Errorf("agent.md = %s", string(agentBytes))
	}
	stdinBytes, err := os.ReadFile(filepath.Join(rec, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdinBytes), &sent); err != nil || sent.Event != "user" || sent.Message.Content != "observe this" {
		t.Errorf("stdin = %q, err=%v", string(stdinBytes), err)
	}

	// Verify conversations clean ran and brain/<cid> was removed while sibling survived.
	if cleanArgs, _ := os.ReadFile(filepath.Join(rec, "clean_args")); strings.TrimSpace(string(cleanArgs)) != "conversations clean --yes "+testUUID1 {
		t.Errorf("clean_args = %q", string(cleanArgs))
	}
	if _, err := os.Stat(ownDir); !os.IsNotExist(err) {
		t.Errorf("own brain dir %s still exists", ownDir)
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Errorf("sibling brain dir %s was removed: %v", keepDir, err)
	}
}

func TestRunExplicitModelAndInvalidEffort(t *testing.T) {
	rec := t.TempDir()
	bin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' "$@" > "`+rec+`/args"
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID2+`","status":"SUCCESS","response":"ok"}'
`)
	r := &Runner{Command: bin, BrainDir: t.TempDir()}

	// Invalid effort fails before invoking subprocess.
	if _, _, err := r.Run(context.Background(), model.Call{Model: "gemini-helium", Effort: "ultra"}, "hi"); err == nil || !strings.Contains(err.Error(), "unknown effort") {
		t.Fatalf("invalid effort err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(rec, "args")); !os.IsNotExist(err) {
		t.Error("subprocess ran despite invalid effort")
	}

	if _, _, err := r.Run(context.Background(), model.Call{Model: "gemini-helium", Effort: "high"}, "hi"); err != nil {
		t.Fatal(err)
	}
	argsBytes, _ := os.ReadFile(filepath.Join(rec, "args"))
	if !strings.Contains(string(argsBytes), "--model\ngemini-helium\n--effort\nhigh") {
		t.Errorf("args = %s", string(argsBytes))
	}
}

func TestRunErrorsRefusalAndLeakLogging(t *testing.T) {
	// Specific policy error code maps to model.ErrRefusal.
	refusalBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID1+`","status":"ERROR","error":"prohibited_content: request declined"}'
`)
	r := &Runner{Command: refusalBin, BrainDir: t.TempDir()}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); !errors.Is(err, model.ErrRefusal) {
		t.Errorf("refusal error err = %v, want ErrRefusal", err)
	}

	// Broad refusal keyword in finished_reason maps to model.ErrRefusal.
	reasonBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID1+`","status":"ERROR","finished_reason":"SAFETY"}'
`)
	r = &Runner{Command: reasonBin, BrainDir: t.TempDir()}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); !errors.Is(err, model.ErrRefusal) {
		t.Errorf("refusal finished_reason err = %v, want ErrRefusal", err)
	}

	// Generic "blocked" API or network errors must NOT map to model.ErrRefusal.
	for _, msg := range []string{
		"Requests to this API ... are blocked. API_KEY_SERVICE_BLOCKED",
		"connection blocked by firewall",
	} {
		nonRefusalBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID2+`","status":"ERROR","error":"`+msg+`"}'
`)
		r = &Runner{Command: nonRefusalBin, BrainDir: t.TempDir()}
		_, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi")
		if err == nil {
			t.Fatalf("%q: expected error", msg)
		}
		if errors.Is(err, model.ErrRefusal) {
			t.Errorf("%q classified as ErrRefusal: %v", msg, err)
		}
		if !strings.Contains(err.Error(), msg) {
			t.Errorf("%q error = %v", msg, err)
		}
	}

	// Non-refusal error reports error message.
	errBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID3+`","status":"ERROR","error":"quota exceeded"}'
`)
	r = &Runner{Command: errBin, BrainDir: t.TempDir()}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); err == nil || !strings.Contains(err.Error(), "quota exceeded") {
		t.Errorf("error = %v, want quota exceeded", err)
	}

	// Crash before emitting conversation_id logs a leak warning and fails cleanly.
	var log bytes.Buffer
	crashBin := fakeAgy(t, `echo "boom" >&2; exit 1`)
	r = &Runner{Command: crashBin, BrainDir: t.TempDir(), Log: &log}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("crash err = %v, want boom", err)
	}
	if !strings.Contains(log.String(), "ended without naming its conversation") {
		t.Errorf("leak log = %q", log.String())
	}

	// Result event with empty conversation_id (e.g. bad model) skips the leak warning.
	log.Reset()
	emptyIDBin := fakeAgy(t, `printf '%s\n' '{"event":"result","conversation_id":"","status":"ERROR","error":"unknown model"}'`)
	r = &Runner{Command: emptyIDBin, BrainDir: t.TempDir(), Log: &log}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); err == nil || !strings.Contains(err.Error(), "unknown model") {
		t.Errorf("empty id err = %v", err)
	}
	if log.Len() != 0 {
		t.Errorf("expected no leak log on finished result with empty id, got %q", log.String())
	}

	// Non-UUID ids (traversal, short UUID prefix, arbitrary text) never run clean or delete files.
	parent := t.TempDir()
	brain := filepath.Join(parent, "brain")
	victim := filepath.Join(parent, "victim")
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, badID := range []string{"../victim", "11111111", "cid-1234"} {
		rec := t.TempDir()
		log.Reset()
		badIDBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then
  echo "ran" > "`+rec+`/cleaned"
  exit 0
fi
printf '%s\n' '{"event":"result","conversation_id":"`+badID+`","status":"SUCCESS","response":"ok"}'
`)
		r = &Runner{Command: badIDBin, BrainDir: brain, Log: &log}
		if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); err != nil {
			t.Fatalf("badID=%q: %v", badID, err)
		}
		if _, err := os.Stat(filepath.Join(rec, "cleaned")); !os.IsNotExist(err) {
			t.Errorf("badID=%q invoked conversations clean", badID)
		}
		if !strings.Contains(log.String(), "unsafe conversation id") {
			t.Errorf("badID=%q log = %q", badID, log.String())
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("victim directory was deleted: %v", err)
	}
}

func TestRunErrorMessagePrefersStderrAndExitError(t *testing.T) {
	// Exit 1 after a SUCCESS result prefers stderr over "SUCCESS".
	bin1 := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID1+`","status":"SUCCESS","response":"ok"}'
echo "broken pipe" >&2
exit 1
`)
	r := &Runner{Command: bin1, BrainDir: t.TempDir()}
	_, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi")
	if err == nil || !strings.Contains(err.Error(), "broken pipe") || strings.Contains(err.Error(), "SUCCESS") {
		t.Errorf("exit-after-success err = %v, want stderr without SUCCESS", err)
	}

	// ERROR result with empty error prefers stderr over "ERROR".
	bin2 := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID2+`","status":"ERROR","error":""}'
echo "auth failed" >&2
exit 1
`)
	r = &Runner{Command: bin2, BrainDir: t.TempDir()}
	_, _, err = r.Run(context.Background(), model.Call{Model: "auto"}, "hi")
	if err == nil || !strings.Contains(err.Error(), "auth failed") {
		t.Errorf("empty-error err = %v, want auth failed", err)
	}

	// Exit 1 with empty stderr and empty error prefers exit error over "SUCCESS".
	bin3 := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID3+`","status":"SUCCESS","response":"ok"}'
exit 1
`)
	r = &Runner{Command: bin3, BrainDir: t.TempDir()}
	_, _, err = r.Run(context.Background(), model.Call{Model: "auto"}, "hi")
	if err == nil || !strings.Contains(err.Error(), "exit status 1") || strings.Contains(err.Error(), "SUCCESS") {
		t.Errorf("exit-status err = %v, want exit status 1", err)
	}
}

func TestRunCleanupLoggingAndCancel(t *testing.T) {
	// Failing clean logs conversation_id and error, and still removes brain dir.
	brain := t.TempDir()
	ownDir := filepath.Join(brain, testUUID1)
	if err := os.MkdirAll(ownDir, 0o755); err != nil {
		t.Fatal(err)
	}
	failCleanBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then
  echo "db locked" >&2
  exit 3
fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID1+`","status":"SUCCESS","response":"ok"}'
`)
	var log bytes.Buffer
	r := &Runner{Command: failCleanBin, BrainDir: brain, Log: &log}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), testUUID1) || !strings.Contains(log.String(), "db locked") || !strings.Contains(log.String(), "exit status 3") {
		t.Errorf("clean failure log = %q", log.String())
	}
	if _, err := os.Stat(ownDir); !os.IsNotExist(err) {
		t.Errorf("brain dir %s still exists after clean failure", ownDir)
	}

	// Timed-out clean logs conversation_id and error.
	log.Reset()
	slowCleanBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then
  sleep 5
  exit 0
fi
printf '%s\n' '{"event":"result","conversation_id":"`+testUUID2+`","status":"SUCCESS","response":"ok"}'
`)
	r = &Runner{Command: slowCleanBin, BrainDir: t.TempDir(), Log: &log, cleanTimeout: 50 * time.Millisecond}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), testUUID2) || !strings.Contains(log.String(), "context deadline exceeded") {
		t.Errorf("clean timeout log = %q", log.String())
	}

	// Context cancel mid-run still cleans up the conversation_id already emitted on stdout.
	rec := t.TempDir()
	brain2 := t.TempDir()
	cancelDir := filepath.Join(brain2, testUUID3)
	if err := os.MkdirAll(cancelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hangBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then
  printf '%s\n' "$*" > "`+rec+`/clean_args"
  exit 0
fi
printf '%s\n' '{"event":"init","conversation_id":"`+testUUID3+`","init":{"model":"gemini-helium"}}'
sleep 10
`)
	log.Reset()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	r = &Runner{Command: hangBin, BrainDir: brain2, Log: &log}
	if _, _, err := r.Run(ctx, model.Call{Model: "auto"}, "hi"); err == nil {
		t.Fatal("expected error on canceled run")
	}
	if cleanArgs, _ := os.ReadFile(filepath.Join(rec, "clean_args")); strings.TrimSpace(string(cleanArgs)) != "conversations clean --yes "+testUUID3 {
		t.Errorf("post-cancel clean_args = %q", string(cleanArgs))
	}
	if _, err := os.Stat(cancelDir); !os.IsNotExist(err) {
		t.Errorf("brain dir %s still exists after canceled run", cancelDir)
	}
	if log.Len() != 0 {
		t.Errorf("unexpected log after successful post-cancel cleanup: %q", log.String())
	}
}

func TestRunNestedStreamShape(t *testing.T) {
	// Nested step_update and result objects matching agy's live stream-json output.
	rec := t.TempDir()
	bin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then
  printf '%s\n' "$*" > "`+rec+`/clean_args"
  exit 0
fi
printf '%s\n' '{"event":"init","init":{"model":"gemini-helium"}}'
printf '%s\n' '{"event":"step_update","step_update":{"conversation_id":"`+testUUID4+`","step_type":"agent_response","text_delta":"part1 "}}'
printf '%s\n' '{"event":"step_update","step_update":{"conversation_id":"`+testUUID4+`","step_type":"agent_response","text_delta":"part2"}}'
printf '%s\n' '{"event":"result","result":{"conversation_id":"`+testUUID4+`","status":"SUCCESS","response":"","usage":{"input_tokens":500,"cache_read_tokens":100,"output_tokens":25}}}'
`)
	var log bytes.Buffer
	r := &Runner{Command: bin, BrainDir: t.TempDir(), Log: &log}
	text, usage, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if text != "part1 part2" {
		t.Errorf("text = %q, want %q", text, "part1 part2")
	}
	if usage.InputTokens != 600 || usage.OutputTokens != 25 || usage.ModelID != "gemini-helium" {
		t.Errorf("usage = %+v", usage)
	}
	if cleanArgs, _ := os.ReadFile(filepath.Join(rec, "clean_args")); strings.TrimSpace(string(cleanArgs)) != "conversations clean --yes "+testUUID4 {
		t.Errorf("clean_args = %q", string(cleanArgs))
	}
	if log.Len() != 0 {
		t.Errorf("unexpected log: %q", log.String())
	}

	// Nested result carrying finished_reason refusal.
	refBin := fakeAgy(t, `
if [ "$1" = "conversations" ]; then exit 0; fi
printf '%s\n' '{"event":"result","result":{"conversation_id":"`+testUUID4+`","status":"ERROR","finished_reason":"RECITATION"}}'
`)
	r = &Runner{Command: refBin, BrainDir: t.TempDir()}
	if _, _, err := r.Run(context.Background(), model.Call{Model: "auto"}, "hi"); !errors.Is(err, model.ErrRefusal) {
		t.Errorf("nested refusal err = %v, want ErrRefusal", err)
	}
}
