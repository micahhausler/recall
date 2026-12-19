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

// A staged settings path that is a symlink holds the graduate back, and
// the binary's settings edit writes nothing.
func TestSettingsEditStaysInTheStagedWorktree(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "ctx", map[string]string{
		"CLAUDE.md":     "- Ask before a push.\n",
		"settings.json": "{\n  \"model\": \"opus\"\n}\n",
	})
	rules := filepath.Join(repo, "CLAUDE.md")
	settings := filepath.Join(repo, "settings.json")
	outside := filepath.Join(base, "outside", "settings.json")
	const outsideText = "{\n  \"model\": \"live\"\n}\n"
	writeFile(t, outside, outsideText)

	// origin holds the link; the live checkout keeps a regular file.
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, settings); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "link")
	gitIn(t, repo, "push", "-q", "origin", "HEAD:main")
	gitIn(t, repo, "reset", "-q", "--hard", "HEAD~1")

	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### graduate: Ask before a push\n- replaces: r-0001\n- enforce: permission\n- permission: ask Bash(git push:*)\n- rule: none\n")
	editor := &model.FakeEditor{Apply: func(input string, dirs []string) (string, error) {
		writeFile(t, filepath.Join(dirs[0], "CLAUDE.md"), "")
		return "Applied[graduate]: Ask before a push -- " + filepath.Join(dirs[0], "CLAUDE.md"), nil
	}}
	a := &Applier{Layout: testLayout, Editor: editor, Publisher: &review.Fake{}, Targets: []string{rules}, Settings: settings, Home: base,
		Bin: filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{Rules: []Rule{{ID: "r-0001", Target: rules, Text: "Ask before a push."}}}}
	plan, err := a.Plan(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready() != 1 {
		t.Fatalf("plan: %+v", plan.Routes)
	}
	res, err := a.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != outsideText {
		t.Errorf("a file outside the worktree changed:\n%s", got)
	}
	for _, o := range res.Outcomes {
		if o.Applied || !strings.Contains(o.Detail, "symlink") {
			t.Errorf("outcome = %+v, want the graduate held back for the symlink", o)
		}
	}
	if len(res.Changes) != 0 {
		t.Errorf("changes = %+v, want none", res.Changes)
	}
}
