package main

import (
	"strings"
	"testing"
	"time"

	importsv1 "github.com/micahhausler/recall/api/imports/v1"
	"github.com/micahhausler/recall/internal/config"
)

// An import that holds a session keeps since where it was, so the sync
// records the step as held, with the command that accepts the copy.
func TestSyncRecordsAnImportThatHoldsASession(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	f.clk.T = monday
	chat := f.src.fakes["chat"]
	chat.Files, chat.Status = map[string]string{"one.jsonl": importedSession}, importsv1.Status{Sessions: 1}
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	step := func() syncStep {
		t.Helper()
		st, ok := loadSyncState(config.SyncStatePath(f.home))
		if !ok {
			t.Fatal("no sync state")
		}
		for _, s := range st.Steps {
			if s.Step == "import chat" {
				return s
			}
		}
		t.Fatal("no import step")
		return syncStep{}
	}
	if s := step(); s.Result != resultOK {
		t.Fatalf("the first import = %+v, want ok", s)
	}

	// The source loses an event.
	chat.Files = map[string]string{"one.jsonl": strings.SplitAfter(importedSession, "\n")[0]}
	f.clk.T = monday.Add(time.Hour)
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("a sync with a held session = %d\n%s\n%s", code, out, errOut)
	}
	if s := step(); s.Result != resultHeld || !strings.Contains(s.Detail, "recall import chat --replace") {
		t.Errorf("the import that held a session = %+v, want held, naming --replace", s)
	}
}
