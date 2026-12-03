package hook

import (
	"strings"
	"testing"
)

func TestReadInput(t *testing.T) {
	in := ReadInput(strings.NewReader(`{"session_id":"s1","transcript_path":"/t/s1.jsonl","cwd":"/w","hook_event_name":"SessionStart","source":"startup","extra":1}`))
	if in.SessionID != "s1" || in.TranscriptPath != "/t/s1.jsonl" || in.CWD != "/w" || in.Event != "SessionStart" {
		t.Errorf("input = %+v", in)
	}
	if got := ReadInput(strings.NewReader("not json")); got != (Input{}) {
		t.Errorf("bad input = %+v, want empty", got)
	}
}

func TestGuarded(t *testing.T) {
	t.Setenv(GuardEnv, "")
	if Guarded() {
		t.Error("guarded with the variable empty")
	}
	t.Setenv(GuardEnv, "1")
	if !Guarded() {
		t.Error("not guarded with the variable set")
	}
}
