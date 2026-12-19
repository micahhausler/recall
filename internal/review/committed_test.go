package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A file named like a revision is a path the branch touched, not a second
// reading of HEAD.
func TestCommittedWithAFileNamedHEAD(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HEAD", "CLAUDE.md"} {
		if err := os.WriteFile(filepath.Join(w.Dir, name), []byte("# rules\n\n- one\n- two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.CommitPaths(ctx, "add: two", []string{"HEAD", "CLAUDE.md"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := w.Committed(ctx)
	if err != nil {
		t.Fatalf("Committed: %v", err)
	}
	if want := []string{"CLAUDE.md", "HEAD"}; !slices.Equal(got, want) {
		t.Errorf("Committed = %q, want %q", got, want)
	}
}

// A file the apply moved is two paths the branch touched.
func TestCommittedListsBothSidesOfAMove(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(w.Dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(w.Dir, "CLAUDE.md"), filepath.Join(w.Dir, "docs", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CommitPaths(ctx, "reword: move the rules", []string{"CLAUDE.md", "docs/CLAUDE.md"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := w.Committed(ctx)
	if err != nil {
		t.Fatalf("Committed: %v", err)
	}
	if want := []string{"CLAUDE.md", "docs/CLAUDE.md"}; !slices.Equal(got, want) {
		t.Errorf("Committed = %q, want %q", got, want)
	}
}
