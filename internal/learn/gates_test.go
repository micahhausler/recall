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

// The reduce and the apply hold back the same proposals.
func TestGatesMatchInReduceAndApply(t *testing.T) {
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	dot := liveRepo(t, base, "dot", map[string]string{"CLAUDE.md": "- Existing rule.\n"})
	if err := os.Symlink(dot, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dot, "CLAUDE.md")
	rejected := strings.TrimSpace(strings.Repeat("Run gofmt before every commit. ", 8))
	fits, linked, over := "Use tabs in config files.", "Name branches after the issue.", "Rebase, never merge, the base branch."
	md := "## Proposals\n\n" +
		"### add: Same title\n- target: ~/dot/CLAUDE.md\n- rule: " + rejected + "\n\n" +
		"### add: Same title\n- target: ~/dot/CLAUDE.md\n- rule: " + fits + "\n\n" +
		"### add: Through a symlink\n- target: ~/link/CLAUDE.md\n- rule: " + linked + "\n\n" +
		"### add: Public note\n- target: ~/dot/notes/example.com/them/upstream.md\n- rule: Use make.\n- evidence: c-0001\n\n" +
		"### skill: Old again\n- target: new skill\n- name: `/old`\n- rule: x\n\n" +
		"### reword: No replaces\n- target: ~/dot/CLAUDE.md\n- rule: Ask before pushing.\n\n" +
		"### note: Unknown kind\n- target: ~/dot/CLAUDE.md\n- rule: x\n\n" +
		"### skill: Bad name\n- target: new skill\n- name: Bad_Name\n- rule: x\n\n" +
		"### skill: Neither\n- rule: x\n\n" +
		"### add: No target\n- rule: x\n\n" +
		"### add: Overflow\n- target: ~/dot/CLAUDE.md\n- rule: " + over + "\n"
	g := Gates{
		Targets: []string{"~/dot/CLAUDE.md"}, Home: base,
		RepoNotes: filepath.Join(dot, "notes"), Public: []string{dot},
		Skills: filepath.Join(dot, "skills"), Taken: []string{"Old"}, NoteHarnesses: []string{"claude"},
		Budget: fileCost(target) + tokenCost(fits) + tokenCost(linked) + tokenCost(over) - 1,
		Ledger: &Ledger{Reviews: []Review{{Kind: "add", Title: "Other", RuleHash: ruleHash(rejected),
			Verdict: review.Closed, Via: "pr", Where: "https://example.com/pull/1", Decided: "2026-11-01"}}},
	}
	want := []int{gateReviewed, 0, 0, gatePublic, gateTaken, gateMalformed,
		gateMalformed, gateMalformed, gateMalformed, gateOffTarget, gateBudget}

	evidence := RunEvidence{"c-0001": {{Session: "s1", Day: "2026-11-01", Repo: "example.com/them/upstream", Harness: "claude"}}}
	props := ParseProposals(md)
	r := &Reducer{Gates: g}
	r.addProposedRepoNotes(props, r.norm)
	holds, _ := r.holdAll(props, evidence)
	for i, h := range holds {
		if h.gate != want[i] {
			t.Errorf("reduce: %q held by gate %d, want %d (%s)", props[i].Title, h.gate, want[i], h.Why)
		}
	}
	annotated, _ := r.annotate(md, props, evidence)
	if !strings.Contains(annotated, "## Malformed proposals\n\nThe model wrote these in a form recall can't apply, "+
		"so they're held back; each line says what's wrong.\n\n- \"No replaces\": ") {
		t.Errorf("malformed section missing its explanation:\n%s", annotated)
	}
	if !strings.Contains(annotated, `- "No target" names no target; the apply holds it back.`) {
		t.Errorf("no target line missing:\n%s", annotated)
	}

	dir := filepath.Join(base, "state", "2026-11-11")
	writeFile(t, filepath.Join(dir, "proposals.md"), md)
	if err := evidence.save(dir); err != nil {
		t.Fatal(err)
	}
	a := &Applier{Gates: g, Editor: &model.FakeEditor{}, Publisher: &review.Fake{},
		Clock: &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)}}
	plan, err := a.Plan(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, rt := range plan.Routes {
		if rt.Skip != holds[i].Why {
			t.Errorf("%q: apply skip %q, reduce hold %q", rt.Title, rt.Skip, holds[i].Why)
		}
	}
}
