package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEnviron(t *testing.T) {
	for _, k := range repoVars {
		t.Setenv(k, "/elsewhere")
	}
	keep := []string{"GIT_SSH_COMMAND=ssh -i key", "GIT_CONFIG_COUNT=0", "GIT_AUTHOR_NAME=you"}
	for _, kv := range keep {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	got := Environ("GIT_DIR=/mine")
	for _, kv := range got {
		if strings.HasSuffix(kv, "=/elsewhere") {
			t.Errorf("%s reached the command", kv)
		}
	}
	for _, kv := range append(keep, "GIT_DIR=/mine") {
		if !slices.Contains(got, kv) {
			t.Errorf("%s was dropped", kv)
		}
	}
}

// Run from another repo's hook or rebase -x, git exports that repo's
// GIT_DIR; a change still lands in its own repo and nowhere else.
func TestChangeUnderAnotherReposEnvironment(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	if err := os.WriteFile(filepath.Join(live, ".git", "info", "exclude"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	run(t, filepath.Dir(other), "init", "-q", other)
	run(t, other, "commit", "-q", "--allow-empty", "-m", "other")
	before := run(t, other, "for-each-ref") + run(t, other, "status", "--porcelain")

	ghEnv := filepath.Join(t.TempDir(), "env")
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nenv >"+ghEnv+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var w *Worktree
	var head string
	t.Run("in the hook", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
		t.Setenv("GIT_WORK_TREE", other)
		t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))
		if root, ok := GitDirs(nil).RepoRoot(ctx, filepath.Join(live, "CLAUDE.md")); !ok || root != live {
			t.Errorf("RepoRoot = %q, %v; want %q", root, ok, live)
		}
		if files, err := GitDirs(nil).Tracked(ctx, live); err != nil || strings.Join(files, ",") != "CLAUDE.md" {
			t.Errorf("Tracked = %v, %v", files, err)
		}
		var err error
		if w, err = GitDirs(nil).AddWorktree(ctx, live, filepath.Join(t.TempDir(), "wt"), "learn-x"); err != nil {
			t.Fatal(err)
		}
		if got, err := w.Ignored(ctx, []string{"a.log", "CLAUDE.md"}); err != nil || strings.Join(got, ",") != "a.log" {
			t.Errorf("Ignored = %v, %v", got, err)
		}
		if err := os.WriteFile(filepath.Join(w.Dir, "CLAUDE.md"), []byte("# rules\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if head, err = w.CommitPaths(ctx, "edit", []string{"CLAUDE.md"}, nil); err != nil || head == "" {
			t.Fatalf("commit %q, %v", head, err)
		}
		if _, err := (&PR{GH: gh}).run(ctx, w.Dir, nil, "", "pr", "list"); err != nil {
			t.Fatal(err)
		}
	})
	if after := run(t, other, "for-each-ref") + run(t, other, "status", "--porcelain"); after != before {
		t.Errorf("the other repo changed:\n%s\nwas\n%s", after, before)
	}
	if got := run(t, live, "rev-parse", "learn-x"); got != head {
		t.Errorf("learn-x is at %s, want %s", got, head)
	}
	if env, err := os.ReadFile(ghEnv); err != nil || strings.Contains(string(env), "GIT_DIR=") {
		t.Errorf("gh got GIT_DIR: %v", err)
	}
}
