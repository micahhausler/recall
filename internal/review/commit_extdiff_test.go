package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The owner's external diff tool, trusted for its exit code, says nothing
// about whether there is something to commit.
func TestCommitPathsIgnoresExternalDiff(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, live, "config", "diff.external", tool)
	run(t, live, "config", "diff.trustExitCode", "true")
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "CLAUDE.md"), []byte("# rules\n\n- one\n- two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commit, err := w.CommitPaths(ctx, "add: two", []string{"CLAUDE.md"}, nil)
	if err != nil || commit == "" {
		t.Errorf("commit %q, %v; want the change committed", commit, err)
	}
}
