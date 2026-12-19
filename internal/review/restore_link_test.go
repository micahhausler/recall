package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Restore removes a file the stage created only inside the worktree's own
// directories: a path through a linked directory is left alone.
func TestRestoreLeavesAPathThroughALinkAlone(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	outside := t.TempDir()
	kept := filepath.Join(outside, "settings.json")
	if err := os.WriteFile(kept, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(live, "conf")); err != nil {
		t.Fatal(err)
	}
	run(t, live, "add", "-A")
	run(t, live, "commit", "-q", "-m", "link")
	run(t, live, "push", "-q", "origin", "HEAD:main")
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(ctx, "conf/settings.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a file outside the worktree is gone: %v", err)
	}
	// A file the stage created in a directory of its own still goes.
	made := filepath.Join(w.Dir, "new", "notes.md")
	if err := os.MkdirAll(filepath.Dir(made), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(made, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(ctx, "new/notes.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(made); !os.IsNotExist(err) {
		t.Errorf("a file the stage created is still there: %v", err)
	}
}
