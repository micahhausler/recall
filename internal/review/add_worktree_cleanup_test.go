package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A context that ends while git adds the worktree leaves no branch and no
// worktree behind, so a retry can add them again.
func TestAddWorktreeCleansUpWhenItsContextEnds(t *testing.T) {
	// Each script outlasts the context on the first checkout only.
	for name, slow := range map[string]func(t *testing.T, live, started string){
		"in a hook": func(t *testing.T, live, started string) {
			hooks := t.TempDir()
			// It closes git's output, so the stopped git returns at once.
			script := "#!/bin/sh\nexec >/dev/null 2>&1\n[ -e '" + started + "' ] && exit 0\n: > '" + started + "'\nsleep 2\n"
			if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			run(t, live, "config", "core.hooksPath", hooks)
		},
		// git leaves the worktree locked.
		"in the checkout": func(t *testing.T, live, started string) {
			filter := filepath.Join(t.TempDir(), "smudge")
			script := "#!/bin/sh\n[ -e '" + started + "' ] && exec cat\n: > '" + started + "'\nsleep 1\nexec cat\n"
			if err := os.WriteFile(filter, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(live, ".git", "info", "attributes"), []byte("*.md filter=slow\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(t, live, "config", "filter.slow.smudge", "'"+filter+"'")
		},
	} {
		t.Run(name, func(t *testing.T) {
			live := clone(t)
			started := filepath.Join(t.TempDir(), "started")
			slow(t, live, started)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(started); err == nil {
						cancel() // as a passed deadline does
						return
					}
					time.Sleep(2 * time.Millisecond)
				}
			}()
			dir := filepath.Join(t.TempDir(), "wt")
			if _, err := GitDirs(nil).AddWorktree(ctx, live, dir, "learn-x"); err == nil {
				t.Fatal("the worktree was added after its context ended")
			}
			if out := run(t, live, "branch", "--list", "learn-x"); out != "" {
				t.Errorf("branch kept: %s", out)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("worktree kept: %v", err)
			}
			w, err := GitDirs(nil).AddWorktree(context.Background(), live, dir, "learn-x")
			if err != nil {
				t.Fatalf("the retry: %v", err)
			}
			if err := w.Remove(context.Background(), false); err != nil {
				t.Error(err)
			}
		})
	}
}

// A failed add leaves a directory that was already there as it was, and
// no branch.
func TestAFailedAddLeavesAnExistingDirectoryAlone(t *testing.T) {
	live := clone(t)
	dir := filepath.Join(t.TempDir(), "wt")
	keep := filepath.Join(dir, "keep.txt")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GitDirs(nil).AddWorktree(context.Background(), live, dir, "learn-x"); err == nil {
		t.Fatal("a worktree was added over a directory that holds a file")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the directory's file: %v", err)
	}
	if out := run(t, live, "branch", "--list", "learn-x"); out != "" {
		t.Errorf("branch kept: %s", out)
	}
}

// An earlier apply's branch that the lookup misses stays as it was when
// the add then fails on it.
func TestAFailedAddKeepsAnEarlierBranch(t *testing.T) {
	// missLookup puts a git on PATH that finds no learn-x branch.
	missLookup := func(t *testing.T) {
		t.Helper()
		real, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		script := "#!/bin/sh\n[ \"$*\" = 'rev-parse --verify --quiet refs/heads/learn-x' ] && exit 1\nexec '" + real + "' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	earlier := func(t *testing.T, live string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "wt")
		run(t, live, "worktree", "add", "-q", "--no-track", "-b", "learn-x", dir, "origin/main")
		if err := os.WriteFile(filepath.Join(dir, "rule.md"), []byte("- two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	t.Run("that holds a commit", func(t *testing.T) {
		live := clone(t)
		dir := earlier(t, live)
		run(t, dir, "add", "-A")
		run(t, dir, "commit", "-q", "-m", "an earlier apply")
		want := run(t, dir, "rev-parse", "HEAD")
		run(t, live, "worktree", "remove", "--force", dir)
		missLookup(t)
		if _, err := GitDirs(nil).AddWorktree(context.Background(), live, dir, "learn-x"); err == nil {
			t.Fatal("a worktree was added over an earlier apply's branch")
		}
		if got := run(t, live, "rev-parse", "--verify", "refs/heads/learn-x^{commit}"); got != want {
			t.Errorf("branch = %s, want %s", got, want)
		}
	})

	t.Run("whose worktree is still there", func(t *testing.T) {
		live := clone(t)
		dir := earlier(t, live)
		missLookup(t)
		if _, err := GitDirs(nil).AddWorktree(context.Background(), live, dir, "learn-x"); err == nil {
			t.Fatal("a worktree was added over an earlier apply's branch")
		}
		if _, err := os.Stat(filepath.Join(dir, "rule.md")); err != nil {
			t.Errorf("the staged file: %v", err)
		}
		if out := run(t, live, "branch", "--list", "learn-x"); out == "" {
			t.Error("the earlier apply's branch is gone")
		}
	})
}
