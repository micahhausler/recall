package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tool message with no end time has no result yet, and one with no
// start time takes its message's.
func TestToolWithoutTimes(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.json")
	body := `{"spaces":[{"sessions":[{"id":"s-0009","directory":"/home/you/src/example","messages":[
 {"type":"INPUT","sentAt":1772452800,"content":"run the long job"},
 {"type":"TOOL","sentAt":1772452801,"content":"{\"name\":\"shell\",\"kind\":\"execute\",\"status\":\"in_progress\",\"rawInput\":{\"command\":\"make all\"}}"}]}]}]}`
	if err := os.WriteFile(source, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--source", source}, request(t, dir), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	data, err := os.ReadFile(filepath.Join(dir, "s-0009.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"kind":"user_prompt"`) ||
		!strings.Contains(lines[1], `"timestamp":"2026-03-02T12:00:01Z","kind":"tool_call"`) {
		t.Errorf("events =\n%s\nwant the prompt, then the call at its message's time", data)
	}
}

// A tool message that failed with no end time keeps its result, at the
// call's time.
func TestFailedToolWithoutAnEndTime(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.json")
	body := `{"spaces":[{"sessions":[{"id":"s-0010","directory":"/home/you/src/example","messages":[
 {"type":"INPUT","sentAt":1772452800,"content":"run the long job"},
 {"type":"TOOL","sentAt":1772452801,"content":"{\"name\":\"shell\",\"kind\":\"execute\",\"status\":\"failed\",\"rawInput\":{\"command\":\"make all\"}}"}]}]}]}`
	if err := os.WriteFile(source, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--source", source}, request(t, dir), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	data, err := os.ReadFile(filepath.Join(dir, "s-0010.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], `"kind":"tool_call"`) ||
		!strings.Contains(lines[2], `"timestamp":"2026-03-02T12:00:01Z","kind":"tool_result"`) || !strings.Contains(lines[2], `"ok":false`) {
		t.Errorf("events =\n%s\nwant the prompt, the call, and its failed result at the call's time", data)
	}
}
