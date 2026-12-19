package skills

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/micahhausler/recall/internal/events"
)

// A quoted name in frontmatter is the bare name sessions invoke.
func TestDiscoverQuotedFrontmatterName(t *testing.T) {
	dir := t.TempDir()
	for name, front := range map[string]string{
		"dq":      "---\nname: \"deploy-check\"\ndescription: \"Use when: deploying\"\n---\nbody\n",
		"sq":      "---\nname: 'lint-fix'\n---\nbody\n",
		"comment": "---\nname: tidy # the tidy skill\n---\nbody\n",
		"sharp":   "---\nname: c#-tools\n---\nbody\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(front), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	found, err := Discover([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range found {
		got[s.Name] = true
	}
	for _, want := range []string{"deploy-check", "lint-fix", "tidy", "c#-tools"} {
		if !got[want] {
			t.Errorf("Discover names = %v, want %q among them", got, want)
		}
	}
	rows := Report(found, nil, []events.Event{
		{Kind: events.SkillInvoked, Skill: "deploy-check", Session: "s1", Timestamp: "2026-03-02T12:00:00Z"},
	})
	for _, r := range rows {
		if r.Name == "deploy-check" && (r.Flag != "" || r.ByModel != 1) {
			t.Errorf("row %+v: an invoked skill on disk is flagged", r)
		}
	}
	if len(rows) != 4 {
		t.Errorf("%d rows, want one per skill: %+v", len(rows), rows)
	}
}
