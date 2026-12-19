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

// A staged settings path whose directory is a link out of the worktree is
// left alone: the file the link leads to is neither written nor removed.
func TestSettingsResetStaysInTheStagedWorktree(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "ctx", map[string]string{
		"CLAUDE.md":          "- one\n",
		"conf/settings.json": "{\n  \"model\": \"opus\"\n}\n",
	})
	rules := filepath.Join(repo, "CLAUDE.md")
	settings := filepath.Join(repo, "conf", "settings.json")
	outside := filepath.Join(base, "outside")
	const outsideText = "{\n  \"model\": \"live\"\n}\n"
	writeFile(t, filepath.Join(outside, "settings.json"), outsideText)

	// origin holds conf as a link; the live checkout keeps a directory.
	if err := os.RemoveAll(filepath.Join(repo, "conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "conf")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "link")
	gitIn(t, repo, "push", "-q", "origin", "HEAD:main")
	gitIn(t, repo, "reset", "-q", "--hard", "HEAD~1")

	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### add: Branch first\n- target: "+rules+"\n- rule: Branch before committing.\n- evidence: s1, s2\n\n"+
		"### graduate: Ask before a push\n- replaces: r-0001\n- enforce: permission\n- permission: ask Bash(git push:*)\n- rule: none\n")
	editor := &model.FakeEditor{Apply: func(input string, dirs []string) (string, error) {
		at := filepath.Join(dirs[0], "CLAUDE.md")
		writeFile(t, at, "- one\n- Branch before committing.\n")
		return "Applied[add]: Branch first -- " + at, nil
	}}
	a := &Applier{Layout: testLayout, Editor: editor, Publisher: &review.Fake{}, Targets: []string{rules}, Settings: settings, Home: base,
		Bin: filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{Rules: []Rule{{ID: "r-0001", Target: rules, Text: "one"}}}}
	plan, err := a.Plan(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready() != 2 {
		t.Fatalf("plan: %+v", plan.Routes)
	}
	res, err := a.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(outside, "settings.json"))
	if err != nil {
		t.Fatalf("a file outside the worktree is gone: %v", err)
	}
	if string(got) != outsideText {
		t.Errorf("a file outside the worktree changed:\n%s", got)
	}
	for _, o := range res.Outcomes {
		if o.Kind == "graduate" && (o.Applied || !strings.Contains(o.Detail, "outside the worktree")) {
			t.Errorf("outcome = %+v, want the graduate held back for the link", o)
		}
	}
	if len(res.Changes) != 1 || len(res.Changes[0].Proposals) != 1 {
		t.Errorf("changes = %+v, want the add alone", res.Changes)
	}
}
