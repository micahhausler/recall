package learn

import (
	"context"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// With two harnesses, a session is judged against the rules in the files
// its own harness loads.
func TestSessionJudgedOnlyAgainstRulesItsHarnessLoads(t *testing.T) {
	claudeFile, kiroFile, shared := "/home/you/.claude/CLAUDE.md", "/home/you/.kiro/steering/rules.md", "/home/you/.agents/base.md"
	rules := []Rule{
		{ID: "r-0001", Target: claudeFile, Text: "Ask before pushing.", TextHash: textHash("Ask before pushing.")},
		{ID: "r-0002", Target: kiroFile, Text: "Use the steering file.", TextHash: textHash("Use the steering file.")},
		{ID: "r-0003", Target: shared, Text: "Keep commits small.", TextHash: textHash("Keep commits small.")},
	}
	readers := map[string][]string{"claude": {claudeFile, shared}, "kiro": {kiroFile, shared}}
	judged := func(harness string, readers map[string][]string) string {
		fake := &model.Fake{Response: "NONE\n"}
		m := mapper(store.NewMem(), fake, rules)
		m.Scoping = &Scoping{Home: "/home/you", Readers: readers}
		evs := []events.Event{{Kind: events.UserPrompt, Text: "go", CWD: "/home/you/notes", Timestamp: "2026-11-01T00:00:00Z"}}
		if _, err := m.MapSession(context.Background(), harness, "k1", evs); err != nil {
			t.Fatal(err)
		}
		return fake.Calls[0].Input
	}
	in := judged("kiro", readers)
	if !strings.Contains(in, "Rule[r-0002]") || !strings.Contains(in, "Rule[r-0003]") {
		t.Errorf("a kiro session isn't judged against the rules kiro loads:\n%s", in)
	}
	if strings.Contains(in, "Rule[r-0001]") {
		t.Errorf("a kiro session is judged against a rule in %s, which only claude loads", claudeFile)
	}
	// A rule another machine wrote under its own home is the same file here.
	far := []Rule{{ID: "r-0004", Target: "/Users/you/.claude/CLAUDE.md", Text: "Ask first.", TextHash: textHash("Ask first.")}}
	rules = append(rules, far...)
	if in := judged("claude", readers); !strings.Contains(in, "Rule[r-0004]") {
		t.Errorf("a claude session isn't judged against a claude rule written under another home:\n%s", in)
	}
	if in := judged("kiro", readers); strings.Contains(in, "Rule[r-0004]") {
		t.Errorf("a kiro session is judged against a claude rule written under another home")
	}
	// A file no harness here loads counts as loaded by all.
	rules = append(rules, Rule{ID: "r-0005", Target: "/home/you/notes/rules.md", Text: "Note it.", TextHash: textHash("Note it.")})
	if in := judged("kiro", readers); !strings.Contains(in, "Rule[r-0005]") {
		t.Errorf("a rule in a file no harness loads isn't judged")
	}
	// One harness, or a harness whose files aren't known, is judged against every rule.
	for name, r := range map[string]map[string][]string{
		"one harness":      {"kiro": {kiroFile}},
		"an import's":      {"claude": {claudeFile}, "kiro": nil},
		"no readers given": nil,
	} {
		if in := judged("kiro", r); !strings.Contains(in, "Rule[r-0001]") {
			t.Errorf("%s: the session isn't judged against every rule", name)
		}
	}
}
