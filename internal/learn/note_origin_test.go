package learn

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/micahhausler/recall/internal/review"
)

// A note newer than its session's own observation keeps the session's
// models and repo in the run's evidence record.
func TestNoteBeforeItsSessionKeepsModels(t *testing.T) {
	lesson := "Shell words that begin with an equals sign must be quoted in zsh."
	s1 := session("s1", "2026-11-01", lesson)
	s1.Models = []string{"claude-new-1"}
	s1.Scope = Scope{Remote: "example.com/you/project"}
	s1.Observations[0].Quote, s1.Observations[0].Source = "quote the equals sign", SourceOwner
	note := SessionObservations{Harness: "claude", Session: "memory:proj/zsh", LastEvent: "2026-11-02T12:00:00Z",
		Observations: []Observation{{Category: CategoryMemory, Text: lesson, Origin: "s1"}}}

	clusters := (&CandidateLedger{}).Cluster([]SessionObservations{s1, note}, "", "2026-11-11")
	if len(clusters) != 1 || clusters[0].Sessions != 1 {
		t.Fatalf("clusters = %+v, want the note and its session as one candidate of one session", clusters)
	}
	e := runEvidence(clusters)
	if got := e.models([]string{clusters[0].ID}); !reflect.DeepEqual(got, []string{"claude-new-1"}) {
		t.Errorf("models behind the candidate = %v, want the session's own [claude-new-1]", got)
	}
	refs := e[clusters[0].ID]
	if len(refs) != 1 || refs[0].Repo != "example.com/you/project" || refs[0].Day != "2026-11-01" || !refs[0].Owner {
		t.Errorf("refs = %+v, want the session as it ran, owner-typed", refs)
	}
}

// A note whose own project has no checkout is placed where the session it
// came from ran.
func TestNoteIsPlacedWhereItsSessionRan(t *testing.T) {
	home := review.Resolve(t.TempDir())
	local := filepath.Join(home, "src", "project", "CLAUDE.md")
	repo := Repo{Root: filepath.Join(home, "src", "project"), Remote: "example.com/you/project", Files: []RepoFile{{Path: local}}}
	lesson := "Shell words that begin with an equals sign must be quoted in zsh."
	in := func(id, day, text string) SessionObservations {
		so := session(id, day, text)
		so.Scope, so.Prompts = Scope{Repo: "~/src/project", Remote: "example.com/you/project"}, 1
		so.Observations[0].Quote, so.Observations[0].Source = "quote the equals sign", SourceOwner
		return so
	}
	// s1 ran in the repo; what it observed there is another lesson.
	s1 := in("s1", "2026-11-01", "Pull request descriptions stay short and high level.")
	s2 := in("s2", "2026-11-03", lesson)
	note := SessionObservations{Harness: "claude", Host: "laptop-a", Session: "memory:-home-you/zsh", LastEvent: "2026-11-02T12:00:00Z",
		Scope:        Scope{CWD: "~"}, // launched at ~, worked in the repo
		Observations: []Observation{{Category: CategoryMemory, Text: lesson, Origin: "s1"}}}

	clusters := (&CandidateLedger{}).Cluster(append(filler(), s1, s2, note), "", "2026-11-11")
	var k Cluster
	for _, c := range clusters {
		if c.Text == lesson {
			k = c
		}
	}
	if k.Sessions != 2 {
		t.Fatalf("candidate = %+v, want the note and s2 as two sessions", k)
	}
	if k.Placed != 2 || len(k.Repos) != 1 {
		t.Errorf("placed %d of %d sessions in %v, want both in the one repo", k.Placed, k.Sessions, k.Repos)
	}
	e := runEvidence(clusters)
	add := Proposal{Kind: "add", Title: "Quote equals", Target: local, Candidates: []string{k.ID}}
	if why := scopeProblem(add, local, []Repo{repo}, e, home, nil); why != "" {
		t.Errorf("an add to the repo's own file is held back: %s", why)
	}
	global := filepath.Join(home, ".claude", "CLAUDE.md")
	if narrowScope(Proposal{Kind: "add", Candidates: []string{k.ID}}, global, []Repo{repo}, e, home) == nil {
		t.Error("a global add resting only on the repo's sessions isn't narrowed to the repo")
	}
}

// A session that recorded no repo is placed by its note, whichever of the
// two is newer.
func TestNotePlacesSessionWithNoRepoInEitherOrder(t *testing.T) {
	lesson := "Shell words that begin with an equals sign must be quoted in zsh."
	for _, sessionDay := range []string{"2026-11-01", "2026-11-03"} {
		s1 := session("s1", sessionDay, lesson)
		s1.Scope = Scope{CWD: "/tmp/scratch"}
		note := SessionObservations{Harness: "claude", Session: "memory:proj/zsh", LastEvent: "2026-11-02T12:00:00Z",
			Scope:        Scope{Repo: "~/src/project", Remote: "example.com/you/project"},
			Observations: []Observation{{Category: CategoryMemory, Text: lesson, Origin: "s1"}}}
		clusters := (&CandidateLedger{}).Cluster([]SessionObservations{s1, note}, "", "2026-11-11")
		if len(clusters) != 1 || clusters[0].Sessions != 1 {
			t.Fatalf("session of %s: clusters = %+v, want the note and its session as one session", sessionDay, clusters)
		}
		if clusters[0].Placed != 1 {
			t.Errorf("session of %s: placed %d of 1 sessions, want it in the note's repo", sessionDay, clusters[0].Placed)
		}
		if refs := runEvidence(clusters)[clusters[0].ID]; len(refs) != 1 || refs[0].Repo != "example.com/you/project" || refs[0].Day != sessionDay {
			t.Errorf("session of %s: refs = %+v, want the session's own day in the note's repo", sessionDay, refs)
		}
	}
}
