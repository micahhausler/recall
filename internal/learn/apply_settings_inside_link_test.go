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

// A staged settings path that runs through a link to another directory of
// the worktree is refused before the model runs: the edit would land at a
// path no proposal was routed to, and the rule would retire unenforced.
func TestSettingsThroughALinkedDirectoryHoldsTheGraduateBack(t *testing.T) {
	ctx := context.Background()
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	repo := liveRepo(t, base, "ctx", map[string]string{
		"CLAUDE.md":                "- one\n",
		"store/conf/settings.json": "{\n  \"model\": \"opus\"\n}\n",
	})
	rules := filepath.Join(repo, "CLAUDE.md")
	settings := filepath.Join(repo, "conf", "settings.json")

	// origin holds conf as a link to store/conf; the live checkout keeps a
	// directory of its own.
	if err := os.Symlink(filepath.Join("store", "conf"), filepath.Join(repo, "conf")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "link")
	gitIn(t, repo, "push", "-q", "origin", "HEAD:main")
	if err := os.Remove(filepath.Join(repo, "conf")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, settings, "{\n  \"model\": \"opus\"\n}\n")
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "a directory here")

	run := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
		"### graduate: Ask before a push\n- replaces: r-0001\n- enforce: permission\n- permission: ask Bash(git push:*)\n- rule: none\n")
	ran := false
	editor := &model.FakeEditor{Apply: func(input string, dirs []string) (string, error) {
		ran = true
		at := filepath.Join(dirs[0], "CLAUDE.md")
		writeFile(t, at, "")
		return "Applied[graduate]: Ask before a push -- " + at, nil
	}}
	pub := &review.Fake{}
	a := &Applier{Layout: testLayout, Editor: editor, Publisher: pub, Targets: []string{rules}, Settings: settings, Home: base,
		Bin: filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
		Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		Ledger: &Ledger{Rules: []Rule{{ID: "r-0001", Target: rules, Text: "one"}}}}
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
	if ran {
		t.Error("the model ran for a graduate the binary can't enforce")
	}
	if len(res.Outcomes) != 1 || res.Outcomes[0].Applied || !strings.Contains(res.Outcomes[0].Detail, "symlink") {
		t.Errorf("outcomes = %+v, want the graduate held back for the link", res.Outcomes)
	}
	if len(res.Changes) != 0 || len(pub.Changes) != 0 {
		t.Errorf("published %+v", res.Changes)
	}
}
