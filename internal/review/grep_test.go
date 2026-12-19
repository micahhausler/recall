package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A top-level file or directory named like the base branch makes a bare
// `git grep <pattern> main` ambiguous.
func TestRuleLandedBaseNamedLikeAPath(t *testing.T) {
	ctx := context.Background()
	live := clone(t)
	rule := "Run the linter before every commit in this repo."
	if err := os.MkdirAll(filepath.Join(live, "main"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "main", "app.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "CLAUDE.md"), []byte("# rules\n\n- one\n- "+rule+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, live, "add", "-A")
	run(t, live, "commit", "-q", "-m", "squashed")
	// Merged locally and not pushed: the local base holds the rule, origin's doesn't.
	p := Published{Repo: live, Base: "origin/main", Branch: "learn-x"}
	if landed, ok := GitDirs(nil).RuleLanded(ctx, p, rule, MergeRange{}); !landed || !ok {
		t.Errorf("landed=%v ok=%v, want true true: the exact bullet is in main", landed, ok)
	}
}
