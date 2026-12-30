package learn

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// A repo rule names its repo's origin, so a machine that holds the repo at
// another path, or not at all, scopes it to that repo's sessions.
func TestRepoRuleIsScopedByItsOrigin(t *testing.T) {
	rule := Rule{ID: "r-0001", Target: "/Users/you/src/project/CLAUDE.md", Repo: "example.com/you/project"}
	for name, s := range map[string]*Scoping{
		"another path": {Home: testHome, Repos: []Repo{{
			Root: testHome + "/code/proj", Remote: "example.com/you/project",
			Files: []RepoFile{{Path: testHome + "/code/proj/CLAUDE.md"}},
		}}},
		"not held": {Home: testHome},
	} {
		if !s.AppliesRule(rule, Scope{Remote: "example.com/You/Project"}) {
			t.Errorf("%s: the rule doesn't apply to a session in its repo", name)
		}
		for what, sc := range map[string]Scope{
			"another repo": {Remote: "example.com/you/other"},
			"no repo":      {CWD: "~/notes"},
		} {
			if s.AppliesRule(rule, sc) {
				t.Errorf("%s: the rule applies to a session in %s", name, what)
			}
		}
	}
	// A session in this machine's checkout that has no origin of its own.
	s := &Scoping{Home: testHome, Repos: []Repo{{Root: testHome + "/code/proj", Remote: "example.com/you/project"}}}
	if !s.AppliesRule(rule, Scope{Repo: "~/code/proj"}) {
		t.Error("the rule doesn't apply to a session in this machine's checkout of its repo")
	}
}

// A ledger written before rules named their repo still loads, and its
// rules get their repo where the target maps to a checkout here.
func TestPathKeyedRulesGetTheirRepo(t *testing.T) {
	var l Ledger
	old := `{"rules":[
		{"id":"r-0001","target":"/Users/you/src/project/CLAUDE.md","text":"Run the tests.","text_hash":"x","created":"2026-01-01"},
		{"id":"r-0002","target":"/home/you/src/project/docs/AGENTS.md","text":"Keep docs short.","text_hash":"y","created":"2026-01-01"},
		{"id":"r-0003","target":"/home/you/.claude/CLAUDE.md","text":"Ask first.","text_hash":"z","created":"2026-01-01"},
		{"id":"r-0004","target":"/home/you/notes/repo-notes/example.com/them/upstream.md","text":"Rebase.","text_hash":"w","created":"2026-01-01"}
	]}`
	if err := json.Unmarshal([]byte(old), &l); err != nil {
		t.Fatal(err)
	}
	repos := []Repo{
		{Root: testHome + "/src/project", Remote: "example.com/you/project", Files: []RepoFile{
			{Path: testHome + "/src/project/CLAUDE.md"}, {Path: testHome + "/src/project/docs/AGENTS.md"},
		}},
		{Remote: "example.com/them/upstream", RepoNote: true, Files: []RepoFile{{Path: testHome + "/notes/repo-notes/example.com/them/upstream.md"}}},
	}
	TagRepos(l.Rules, repos, testHome)
	for _, want := range []struct{ id, repo string }{
		{"r-0001", "example.com/you/project"},
		{"r-0002", "example.com/you/project"},
		{"r-0003", ""},
		{"r-0004", "example.com/them/upstream"},
	} {
		var r Rule
		for _, x := range l.Rules {
			if x.ID == want.id {
				r = x
			}
		}
		if r.Repo != want.repo {
			t.Errorf("%s: repo %q, want %q", want.id, r.Repo, want.repo)
		}
	}
	data, err := ledgerBytes(&l)
	if err != nil {
		t.Fatal(err)
	}
	var back Ledger
	if err := json.Unmarshal(data, &back); err != nil || back.Rules[0].Repo != "example.com/you/project" {
		t.Errorf("round trip: %v, %+v", err, back.Rules)
	}
}

// The map judges a session in a repo held at another path here against
// that repo's rule, and a session elsewhere not.
func TestMapJudgesARepoRuleByOrigin(t *testing.T) {
	rules := []Rule{{ID: "r-0001", Target: "/Users/you/src/project/CLAUDE.md", Repo: "example.com/you/project",
		Text: "Run the tests.", TextHash: textHash("Run the tests.")}}
	judged := func(sc Scope, locate Locator) string {
		fake := &model.Fake{Response: "NONE\n"}
		m := mapper(store.NewMem(), fake, rules)
		m.Home, m.Locate = "/home/you", locate
		m.Scoping = &Scoping{Home: "/home/you"}
		evs := []events.Event{{Kind: events.UserPrompt, Text: "go", CWD: "/home/you/code/proj", Timestamp: "2026-11-01T00:00:00Z", Repo: sc.Remote}}
		if _, err := m.MapSession(context.Background(), "claude", "k1", evs); err != nil {
			t.Fatal(err)
		}
		return fake.Calls[0].Input
	}
	in := judged(Scope{}, func(string) (string, string) { return "/home/you/code/proj", "example.com/you/project" })
	if !strings.Contains(in, "Rule[r-0001]") {
		t.Errorf("a session in the repo, held at another path, isn't judged against its rule:\n%s", in)
	}
	in = judged(Scope{}, func(string) (string, string) { return "/home/you/code/other", "example.com/you/other" })
	if strings.Contains(in, "Rule[r-0001]") {
		t.Errorf("a session in another repo is judged against the rule")
	}
}

// A rule that moves out of a repo loses the repo it named.
func TestMovedRuleLeavesItsRepo(t *testing.T) {
	dir := t.TempDir()
	repoFile := filepath.Join(dir, "project", "CLAUDE.md")
	global := filepath.Join(dir, "global.md")
	writeFile(t, repoFile, "# Rules\n")
	writeFile(t, global, "# Rules\n\n- Run the tests.\n")
	l := &Ledger{Rules: []Rule{{ID: "r-0001", Target: repoFile, Repo: "example.com/you/project", Text: "Run the tests.", TextHash: textHash("Run the tests.")}}}
	if _, err := l.SyncTargets([]string{repoFile, global}, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if r := l.Rules[0]; r.Target != global || r.Repo != "" {
		t.Errorf("moved rule = %+v, want the global target and no repo", r)
	}
}
