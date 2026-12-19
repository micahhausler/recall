package learn

import "testing"

// Each repo's look-around repeat is its own candidate.
func TestRepeatsOfTwoReposStayApart(t *testing.T) {
	in := func(id, repo string, signals ...Signal) SessionObservations {
		so := session(id, "2026-11-01")
		so.Scope, so.Prompts, so.Signals = Scope{Remote: repo}, 1, signals
		return so
	}
	a := []Signal{{"Read", "README.md"}, {"Bash", "ls internal"}}
	b := []Signal{{"Read", "package.json"}, {"Glob", "src/**/*.ts"}}
	window := append(filler(),
		in("a1", "example.com/you/alpha", a...), in("a2", "example.com/you/alpha", a...), in("a3", "example.com/you/alpha", a...),
		in("b1", "example.com/you/beta", b...), in("b2", "example.com/you/beta", b...), in("b3", "example.com/you/beta", b...),
	)
	cl := &CandidateLedger{}
	clusters := cl.Cluster(withRepeats(window, "", 0), "", "2026-11-11")
	var repeats []Cluster
	for _, k := range clusters {
		if k.Category == CategoryRepeat {
			repeats = append(repeats, k)
		}
	}
	if len(repeats) != 2 {
		t.Fatalf("repeat candidates = %d, want one per repo", len(repeats))
	}
	for _, k := range repeats {
		if len(k.Repos) != 1 || k.Sessions != 3 {
			t.Errorf("candidate %s: %d sessions in %v, want 3 sessions of one repo", k.ID, k.Sessions, k.Repos)
		}
	}
	if got := repoNoteRemotes(clusters, []string{"claude"}); len(got) != 2 {
		t.Errorf("repo notes offered for %v, want both repos", got)
	}

	// A fourth session changes the counts in the text, not the candidate.
	first := map[string]string{}
	for _, k := range repeats {
		first[k.Repos[0]] = k.ID
	}
	window = append(window, in("a4", "example.com/you/alpha", a...))
	for _, k := range cl.Cluster(withRepeats(window, "", 0), "", "2026-11-18") {
		if k.Category != CategoryRepeat {
			continue
		}
		want := 3
		if k.Repos[0] == "example.com/you/alpha" {
			want = 4
		}
		if k.ID != first[k.Repos[0]] || k.Sessions != want {
			t.Errorf("%s: candidate %s with %d sessions, want %s with %d", k.Repos[0], k.ID, k.Sessions, first[k.Repos[0]], want)
		}
	}
	if n := len(cl.Candidates); n != len(clusters) {
		t.Errorf("candidates = %d after a second run, want the first run's %d", n, len(clusters))
	}
}

// Each recurring failure is its own candidate.
func TestDistinctFailureRepeatsStayApart(t *testing.T) {
	in := func(id string, f Signal) SessionObservations {
		so := session(id, "2026-11-01")
		so.Prompts, so.Failures = 1, []Signal{f}
		return so
	}
	git := Signal{Tool: "Bash", Input: "Exit code 128 fatal: not a git repository (or any of the parent directories): .git"}
	npm := Signal{Tool: "Bash", Input: "Exit code 1 npm error Missing script: \"lint\""}
	window := append(filler(),
		in("a1", git), in("a2", git), in("a3", git),
		in("b1", npm), in("b2", npm), in("b3", npm),
	)
	n := 0
	for _, k := range (&CandidateLedger{}).Cluster(withRepeats(window, "", 3), "", "2026-11-11") {
		if k.Category != CategoryRepeat {
			continue
		}
		n++
		if k.Sessions != 3 {
			t.Errorf("candidate %s counts %d sessions, want the 3 of one failure: %s", k.ID, k.Sessions, k.Text)
		}
	}
	if n != 2 {
		t.Errorf("failure candidates = %d, want 2", n)
	}
}
