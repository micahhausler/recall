package main

import (
	"path/filepath"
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
