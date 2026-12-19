package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	importsv1 "github.com/micahhausler/recall/api/imports/v1"
)

var update = flag.Bool("update", false, "rewrite testdata/expected from the source")

func request(t *testing.T, dir string) string {
	t.Helper()
	b, err := json.Marshal(importsv1.Import{APIVersion: importsv1.APIVersion, Kind: importsv1.Kind,
		Spec: &importsv1.Spec{Name: "example", OutputDir: dir, Limits: importsv1.DefaultLimits}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The source maps to the expected events, one file per session.
func TestMapsTheSource(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--source", filepath.Join("testdata", "source.json")}, request(t, dir), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var answer importsv1.Import
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil || answer.Status == nil ||
		*answer.Status != (importsv1.Status{Sessions: 2, Filtered: 1}) {
		t.Errorf("answer = %s, %v", stdout.String(), err)
	}
	got, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	var names []string
	for _, path := range got {
		name := filepath.Base(path)
		names = append(names, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join("testdata", "expected", name)
		if *update {
			os.MkdirAll(filepath.Dir(want), 0o755)
			if err := os.WriteFile(want, data, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		expected, err := os.ReadFile(want)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(expected) {
			t.Errorf("%s =\n%s\nwant\n%s", name, data, expected)
		}
	}
	if want := []string{"chat-c-0001.jsonl", "s-0001.jsonl"}; !reflect.DeepEqual(names, want) {
		t.Errorf("sessions = %v, want %v", names, want)
	}
}

// A message that maps to no event, such as an answer stopped before any
// text or a prompt that is only an attachment, passes its parent on to
// its replies.
func TestSilentMessageKeepsTheTree(t *testing.T) {
	const first = `{"uuid":"u-1","sender":"human","parent_message_uuid":"00000000-0000-4000-8000-000000000000","created_at":"2026-03-02T12:00:00Z",`
	for name, tc := range map[string]struct{ messages, want string }{
		"stopped answer": {first + `"content":[{"type":"text","text":"summarize the log"}]},
 {"uuid":"a-1","sender":"assistant","parent_message_uuid":"u-1","created_at":"2026-03-02T12:00:03Z","content":[{"type":"thinking","text":"..."}]},
 {"uuid":"u-2","sender":"human","parent_message_uuid":"a-1","created_at":"2026-03-02T12:01:00Z","content":[{"type":"text","text":"try again, shorter"}]}`,
			"u-1< u-2<u-1"},
		"attachment only": {first + `"content":[{"type":"text","text":""}]},
 {"uuid":"a-1","sender":"assistant","parent_message_uuid":"u-1","created_at":"2026-03-02T12:00:03Z","content":[{"type":"text","text":"The file lists three checks."}]}`,
			"a-1<"},
	} {
		source := filepath.Join(t.TempDir(), "source.json")
		body := `{"conversations":[{"uuid":"c-0002","chat_messages":[` + tc.messages + `]}]}`
		if err := os.WriteFile(source, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), []string{"--source", source}, request(t, dir), &stdout, &stderr); code != 0 {
			t.Errorf("%s: exit %d: %s", name, code, strings.TrimSpace(stderr.String()))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "chat-c-0002.jsonl"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var tree []string
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var e struct {
				MessageID string `json:"message_id"`
				ParentID  string `json:"parent_id"`
			}
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			tree = append(tree, e.MessageID+"<"+e.ParentID)
		}
		if got := strings.Join(tree, " "); got != tc.want {
			t.Errorf("%s: tree = %q, want %q", name, got, tc.want)
		}
	}
}

func TestSourceErrorsPrintNoAnswer(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte("{"), 0o644)
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no source":         {nil, 2, "Usage:"},
		"missing source":    {[]string{"--source", filepath.Join(dir, "missing.json")}, 1, "no such file"},
		"unreadable source": {[]string{"--source", bad}, 1, "bad.json"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), tc.args, request(t, dir), &stdout, &stderr); code != tc.code {
			t.Errorf("%s: exit %d, want %d", name, code, tc.code)
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%s: stdout %q, stderr %q", name, stdout.String(), stderr.String())
		}
	}
}

// A conversation with nothing to map is left out, and the rest import.
func TestEmptyConversationIsLeftOut(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.json")
	body := `{"conversations":[{"uuid":"c-0002","chat_messages":[]},{"uuid":"c-0003","chat_messages":[
 {"uuid":"u-1","sender":"human","parent_message_uuid":"00000000-0000-4000-8000-000000000000","created_at":"2026-03-02T12:00:00Z","content":[{"type":"text","text":"hello"}]}]}]}`
	if err := os.WriteFile(source, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--source", source}, request(t, dir), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	if !strings.Contains(stdout.String(), `"sessions":1`) {
		t.Errorf("answer = %s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "chat-c-0003.jsonl")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "chat-c-0002.jsonl")); !os.IsNotExist(err) {
		t.Errorf("the empty conversation left a file: %v", err)
	}
}
