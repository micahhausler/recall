package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A path is a path, not a pattern: committing docs/[a].md leaves docs/a.md
// for its own proposal's commit.
func TestCommitPathsIsLiteral(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	for _, name := range []string{"docs/[a].md", "docs/a.md"} {
		if err := os.MkdirAll(filepath.Join(live, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(live, name), []byte("- one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(t, live, "add", "-A")
	run(t, live, "commit", "-q", "-m", "docs")
	run(t, live, "push", "-q", "origin", "HEAD:main")
	w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"docs/[a].md", "docs/a.md"} {
		if err := os.WriteFile(filepath.Join(w.Dir, name), []byte("- one\n- two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first, err := w.CommitPaths(ctx, "add: first", []string{"docs/[a].md"}, nil)
	if err != nil || first == "" {
		t.Fatalf("commit %q, %v", first, err)
	}
	if got := run(t, w.Dir, "show", "--name-only", "--format=", first); got != "docs/[a].md" {
		t.Errorf("the first proposal's commit carries %q, want only docs/[a].md", strings.ReplaceAll(got, "\n", ", "))
	}
	// Restore is literal too.
	if err := os.WriteFile(filepath.Join(w.Dir, "docs/[a].md"), []byte("scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "docs/a.md"), []byte("- one\n- two\n- three\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(ctx, "docs/[a].md"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Dir, "docs/a.md")); !strings.Contains(string(data), "three") {
		t.Errorf("restoring docs/[a].md put docs/a.md back too: %q", data)
	}
}

// A pathspec switch in the environment changes nothing: git still reads
// each path as one file's name.
func TestPathsUnderAPathspecSwitch(t *testing.T) {
	for _, v := range []string{"GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS", "GIT_LITERAL_PATHSPECS"} {
		t.Run(v, func(t *testing.T) {
			ctx := context.Background()
			live := clone(t)
			if err := os.WriteFile(filepath.Join(live, ".git", "info", "exclude"), []byte("*.log\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(live, "a.log"), []byte("noise\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv(v, "1")
			if GitDirs(nil).UntrackedLive(ctx, filepath.Join(live, "CLAUDE.md")) {
				t.Error("a tracked file reads as untracked")
			}
			if !GitDirs(nil).UntrackedLive(ctx, filepath.Join(live, "a.log")) {
				t.Error("an untracked file reads as tracked")
			}
			if !GitDirs(nil).IgnoredLive(ctx, filepath.Join(live, "a.log")) {
				t.Error("an ignored file reads as not ignored")
			}
			w, err := GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := w.Ignored(ctx, []string{"a.log", "CLAUDE.md"}); err != nil || strings.Join(got, ",") != "a.log" {
				t.Errorf("Ignored = %v, %v; want a.log", got, err)
			}
			file := filepath.Join(w.Dir, "CLAUDE.md")
			if err := os.WriteFile(file, []byte("# rules\n\n- one\n- two\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if diff, err := w.Stage(ctx, []string{"CLAUDE.md"}); err != nil || !strings.Contains(diff, "+- two") {
				t.Errorf("Stage: %v\n%s", err, diff)
			}
			head, err := w.CommitPaths(ctx, "add: two", []string{"CLAUDE.md"}, nil)
			if err != nil || head == "" {
				t.Fatalf("commit %q, %v", head, err)
			}
			if err := os.WriteFile(file, []byte("scratch\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := w.Restore(ctx, "CLAUDE.md"); err != nil {
				t.Error(err)
			}
			if data, _ := os.ReadFile(file); !strings.Contains(string(data), "- two") {
				t.Errorf("after Restore the file holds %q", data)
			}
		})
	}
}
