package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/harness/adapters"
)

// A directory named through a link reads the same events as the directory
// itself.
func TestReadPathFollowsALinkedDirectory(t *testing.T) {
	root := t.TempDir()
	h, err := adapters.Open(config.HarnessClaude, config.HarnessSettings{Source: filepath.Join(root, "home", ".claude", "projects"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(root, "kept")
	if err := os.MkdirAll(filepath.Join(kept, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","uuid":"u1","sessionId":"s1","timestamp":"2026-11-01T10:00:00Z","cwd":"/home/you/src/project","message":{"role":"user","content":"fix the flaky test"}}` + "\n"
	if err := os.WriteFile(filepath.Join(kept, "p", "s1.jsonl"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "linked")
	if err := os.Symlink(kept, linked); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{kept, linked} {
		evs, err := readPath([]harness.Harness{h}, path, "laptop-a", func(p string, err error) { t.Errorf("skipped %s: %v", p, err) })
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].Session != "s1" {
			t.Errorf("%s: events = %+v, want the session's one prompt", path, evs)
		}
	}
}
