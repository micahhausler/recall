package learn

import "testing"

// A repo file's rule, written with the proposing machine's home in its
// target, applies on another machine only to that repo's sessions.
func TestRepoRuleFromAnotherHomeAppliesToItsRepoOnly(t *testing.T) {
	s := &Scoping{Home: testHome, Repos: []Repo{{
		Root:   testHome + "/src/project",
		Remote: "example.com/you/project",
		Files:  []RepoFile{{Path: testHome + "/src/project/CLAUDE.md"}},
	}}}
	target := "/Users/you/src/project/CLAUDE.md"
	if !s.Applies(target, Scope{Remote: "example.com/you/project"}) {
		t.Error("the rule doesn't apply to a session in its own repo")
	}
	for name, sc := range map[string]Scope{
		"another repo": {Remote: "example.com/you/other"},
		"no repo":      {},
	} {
		if s.Applies(target, sc) {
			t.Errorf("the rule applies to a session in %s", name)
		}
	}
	// A file outside every repo still applies everywhere.
	for _, global := range []string{"/Users/you/.claude/CLAUDE.md", "/srv/rules.md", "/Users"} {
		if !s.Applies(global, Scope{Remote: "example.com/you/other"}) {
			t.Errorf("%s doesn't apply to every session", global)
		}
	}
}
