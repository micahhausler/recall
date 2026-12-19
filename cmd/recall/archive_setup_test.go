package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/archive"
)

// --lookback takes 1 or more; 0 and below are usage errors before anything runs.
func TestLookbackZeroIsUsageError(t *testing.T) {
	for _, args := range [][]string{
		{"archive", "--lookback", "0"},
		{"archive", "--lookback", "-1"},
		{"archive-chats", "run", "--lookback", "0"},
		{"archive-chats", "--lookback", "0"},
	} {
		_, ac := recordExec(t)
		code, _, errText := capture(t, args...)
		if code != 2 || len(*ac) != 0 || !strings.Contains(errText, "--lookback must be at least 1") {
			t.Errorf("recall %v = %d, %q, ran %v; want 2 and nothing run", args, code, errText, *ac)
		}
	}
	_, ac := recordExec(t)
	if code, _, errText := capture(t, "archive", "--lookback", "1"); code != 0 || len(*ac) != 1 || (*ac)[0].o.lookback != 1 {
		t.Errorf("--lookback 1 = %d, %q, %v", code, errText, *ac)
	}
}

// With more than one harness, each tarball takes its harness's name before
// OUT's file name, beside it, whatever directory OUT names.
func TestArchiveBuildNamesEachHarnessBesideOut(t *testing.T) {
	home := tempHome(t, "[harness.chat]\nformat = \"events\"\n")
	w := archive.Week{Year: 2026, Num: 45}
	start, _ := w.Bounds(time.Local)
	when := start.Add(time.Hour)
	for _, path := range []string{
		filepath.Join(home, ".claude", "projects", "p", "s.jsonl"),
		filepath.Join(home, ".local", "state", "recall", "import", "chat", "sessions", "c.jsonl"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	code, out, errText := capture(t, "archive", "build", "2026-W45", filepath.Join(dir, "week.tar.zst"))
	if code != 0 {
		t.Fatalf("archive build exited %d: %s%s", code, out, errText)
	}
	for _, name := range []string{"chat-week.tar.zst", "claude-week.tar.zst"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s wasn't written: %v", name, err)
		}
	}
}
