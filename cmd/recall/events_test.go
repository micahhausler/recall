package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/harness/adapters"
)

// An archive kept under a directory named like another harness is read by
// the harness its own key names.
func TestHarnessForTakesTheNearestSegment(t *testing.T) {
	root := t.TempDir()
	var hs []harness.Harness
	for _, name := range []string{config.HarnessClaude, config.HarnessCodex} {
		h, err := adapters.Open(name, config.HarnessSettings{Source: filepath.Join(root, "home", "."+name, "sessions"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		hs = append(hs, h)
	}
	for path, want := range map[string]string{
		filepath.Join(root, "claude", "store", "codex", "laptop-a", "2026-W45.tar.zst"):  "codex",
		filepath.Join(root, "store", "claude", "laptop-a", "2026-W45.tar.zst"):           "claude",
		filepath.Join(root, "home", ".codex", "sessions", "2026", "11", "02", "r.jsonl"): "codex",
	} {
		if got := harnessFor(hs, path).Name(); got != want {
			t.Errorf("harnessFor(%s) = %s, want %s", path, got, want)
		}
	}
}

// A week's archive under its own key is read by the harness the key names,
// even on a host named like another harness.
func TestHarnessForReadsAnArchiveKey(t *testing.T) {
	root := t.TempDir()
	var hs []harness.Harness
	for _, name := range []string{config.HarnessClaude, config.HarnessCodex} {
		h, err := adapters.Open(name, config.HarnessSettings{Source: filepath.Join(root, "home", "."+name, "sessions"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		hs = append(hs, h)
	}
	for path, want := range map[string]string{
		filepath.Join(root, "store", "claude", "codex", "2026", "W45.tar.zst"):             "claude",
		filepath.Join(root, "store", "codex", "claude", "2026", "W45.tar.zst"):             "codex",
		filepath.Join(root, "claude", "store", "codex", "laptop-a", "2026", "W45.tar.zst"): "codex",
	} {
		if got := harnessFor(hs, path).Name(); got != want {
			t.Errorf("harnessFor(%s) = %s, want %s", path, got, want)
		}
	}
}

// One session that can't be read is skipped with a warning, the rest print,
// and the exit code is 1.
func TestEventsSkipsAnUnreadableSession(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	home := tempHome(t, "")
	dir := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s1", "s2"} {
		line := `{"type":"user","uuid":"u-` + id + `","sessionId":"` + id + `","timestamp":"2026-11-01T10:00:00Z","cwd":"/home/you/src/project","message":{"role":"user","content":"fix the flaky test"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "s2.jsonl"), 0); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"events"}, {"events", dir}} {
		code, out, errText := capture(t, args...)
		if code != 1 || !strings.Contains(out, `"session":"s1"`) || !strings.Contains(errText, "s2.jsonl") {
			t.Errorf("%v = %d, stdout %q, stderr %q; want s1 printed, s2 named, and exit 1", args, code, out, errText)
		}
	}
}
