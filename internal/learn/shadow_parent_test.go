package learn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
)

// A .claude directory that resolves outside its worktree stops the run
// before the model is called.
func TestShadowStaysInsideItsWorktree(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "dot", map[string]string{"sub/.claude/CLAUDE.md": "# Rules\n\n- one\n"})
	target := filepath.Join(repo, "sub", ".claude", "CLAUDE.md")
	outside := filepath.Join(base, "outside")
	const outsideText = "outside-only-text\n"
	writeFile(t, filepath.Join(outside, ".claude", "CLAUDE.md"), outsideText)

	// origin holds sub as a link; the live checkout keeps a directory.
	if err := os.RemoveAll(filepath.Join(repo, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "sub")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "link")
	gitIn(t, repo, "push", "-q", "origin", "HEAD:main")
	gitIn(t, repo, "reset", "-q", "--hard", "HEAD~1")

	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n### add: Branch first\n- target: "+target+
		"\n- rule: Branch before committing.\n- evidence: s1, s2\n")
	editor := &model.FakeEditor{Apply: func(input string, dirs []string) (string, error) {
		for _, line := range strings.Split(input, "\n") {
			if p, ok := strings.CutPrefix(line, "- edit: "); ok {
				writeFile(t, p, "# Rules\n\n- one\n- Branch before committing.\n")
				return "Applied[add]: Branch first -- " + p, nil
			}
		}
		return "", nil
	}}
	a := &Applier{Layout: testLayout, Editor: editor, Publisher: &review.Fake{}, Targets: []string{target}, Home: base,
		Bin: filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{}}
	plan, err := a.Plan(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready() != 1 {
		t.Fatalf("plan: %+v", plan.Routes)
	}
	if _, err := a.Run(ctx, plan); err == nil || !strings.Contains(err.Error(), "outside the worktree") {
		t.Errorf("run: %v, want it stopped for a directory outside the worktree", err)
	}
	if len(editor.Calls) != 0 {
		t.Errorf("the model was called %d time(s)", len(editor.Calls))
	}
	got, err := os.ReadFile(filepath.Join(outside, ".claude", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != outsideText {
		t.Errorf("a file outside the worktree changed:\n%s", got)
	}
	if out := gitIn(t, repo, "branch", "--list", plan.Branch); out != "" {
		t.Errorf("branch kept after the stopped run: %s", out)
	}
}
