package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/lint"
	"github.com/micahhausler/recall/internal/review"
)

// With two harnesses on, one long line in a file Claude loads neither holds
// back every Claude-only lesson nor lets a Kiro-only one into a shared file.
func TestHarnessScopeSurvivesLongLine(t *testing.T) {
	home := review.Resolve(t.TempDir())
	base := filepath.Join(home, ".agents", "base.md")
	claudeMD := filepath.Join(home, ".claude", "CLAUDE.md")
	steering := filepath.Join(home, ".kiro", "steering", "AGENTS.md")
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(base, "- one rule\n")
	write(claudeMD, "@~/.agents/base.md\n\n![diagram](data:image/png;base64,"+strings.Repeat("A", 70<<10)+")\n")
	write(steering, "[base](../../.agents/base.md)\n")
	l := &lint.Linter{Home: home}
	readers := map[string][]string{"claude": l.Reach([]string{claudeMD}), "kiro": l.Reach([]string{steering})}
	own := map[string]string{"claude": claudeMD, "kiro": steering}
	e := RunEvidence{"c-claude": {{Session: "s1", Harness: "claude"}}, "c-kiro": {{Session: "s2", Harness: "kiro"}}}
	add := func(c string) Proposal { return Proposal{Kind: "add", Candidates: []string{c}} }
	if got := harnessScope(add("c-claude"), claudeMD, nil, e, readers, own, home); got != "" {
		t.Errorf("a claude-only add aimed at claude's own file is held back: %s", got)
	}
	if got := harnessScope(add("c-kiro"), base, nil, e, readers, own, home); !strings.Contains(got, "claude loads") {
		t.Errorf("a kiro-only add aimed at a file claude loads too = %q, want it held back", got)
	}
}
