package learn

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/micahhausler/recall/internal/review"
)

// stagedLanded appends rule as a bullet to rel in a fresh worktree of a repo
// set up by config, stages it the way land does, and returns what
// landedRules reads from the staged diff.
func stagedLanded(t *testing.T, rel, rule string, config ...string) (map[string]string, string) {
	t.Helper()
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	live := liveRepo(t, base, "dotfiles", map[string]string{rel: "# Rules\n\n- one\n"})
	for i := 0; i+1 < len(config); i += 2 {
		gitIn(t, live, "config", config[i], config[i+1])
	}
	w, err := review.GitDirs(nil).AddWorktree(ctx, live, filepath.Join(base, "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(w.Dir, rel), "# Rules\n\n- one\n- "+rule+"\n")
	diff, err := w.Stage(ctx, []string{rel})
	if err != nil {
		t.Fatal(err)
	}
	plan := &Plan{Routes: []Route{{ID: "p-01", Proposal: Proposal{Kind: "add", Title: "Vet first", Rule: "Run go vet before you say a change is done."}}}}
	applied := []Outcome{{Route: "p-01", Applied: true}}
	return landedRules(plan, applied, diff, w.Dir), diff
}

const tightened = "Run go vet before saying a change is done."

func TestLandedRulesPlainPath(t *testing.T) {
	landed, diff := stagedLanded(t, "CLAUDE.md", tightened)
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%s", landed, diff)
	}
}

// git ends a +++ line with a tab when the path holds a space.
func TestLandedRulesPathWithSpace(t *testing.T) {
	landed, diff := stagedLanded(t, "docs/style guide.md", tightened)
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%q", landed, diff)
	}
}

// The owner's diff.mnemonicPrefix names the sides c/ and i/, not a/ and b/.
func TestLandedRulesMnemonicPrefix(t *testing.T) {
	landed, diff := stagedLanded(t, "CLAUDE.md", tightened, "diff.mnemonicPrefix", "true")
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%s", landed, diff)
	}
}

// The owner's diff.noprefix drops the a/ and b/.
func TestLandedRulesNoPrefix(t *testing.T) {
	landed, diff := stagedLanded(t, "b/CLAUDE.md", tightened, "diff.noprefix", "true")
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%s", landed, diff)
	}
}

// The owner's external diff tool prints its own format.
func TestLandedRulesExternalDiff(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "sidebyside")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"side by side: $1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	landed, diff := stagedLanded(t, "CLAUDE.md", tightened, "diff.external", tool)
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%s", landed, diff)
	}
}

// color.diff = always colors a diff that isn't going to a terminal.
func TestLandedRulesColorAlways(t *testing.T) {
	landed, diff := stagedLanded(t, "CLAUDE.md", tightened, "color.diff", "always")
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%q", landed, diff)
	}
}

// stagedLandedIn is stagedLanded with the file's text before and after given.
func stagedLandedIn(t *testing.T, rel, before, after string, config ...string) (map[string]string, string) {
	t.Helper()
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	live := liveRepo(t, base, "dotfiles", map[string]string{rel: before})
	for i := 0; i+1 < len(config); i += 2 {
		gitIn(t, live, "config", config[i], config[i+1])
	}
	w, err := review.GitDirs(nil).AddWorktree(ctx, live, filepath.Join(base, "wt"), "learn-x")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(w.Dir, rel), after)
	diff, err := w.Stage(ctx, []string{rel})
	if err != nil {
		t.Fatal(err)
	}
	plan := &Plan{Routes: []Route{{ID: "p-01", Proposal: Proposal{Kind: "add", Title: "Vet first", Rule: "Run go vet before you say a change is done."}}}}
	applied := []Outcome{{Route: "p-01", Applied: true}}
	return landedRules(plan, applied, diff, w.Dir), diff
}

// diff.suppressBlankEmpty prints an empty context line with no leading space.
func TestLandedRulesSuppressBlankEmpty(t *testing.T) {
	before := "# Rules\n\n- one\n\nMore text.\n"
	after := "# Rules\n\n- one\n\n- " + tightened + "\n\nMore text.\n"
	landed, diff := stagedLandedIn(t, "CLAUDE.md", before, after, "diff.suppressBlankEmpty", "true")
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%q", landed, diff)
	}
}

// A path git quotes, with a space in it too.
func TestLandedRulesQuotedPathWithSpace(t *testing.T) {
	landed, diff := stagedLanded(t, "docs/caf\u00e9 guide.md", tightened)
	if landed["p-01"] != tightened {
		t.Errorf("landed = %v, want the bullet in the file\n%q", landed, diff)
	}
}
