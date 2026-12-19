package learn

import "testing"

// A result whose call the transcript doesn't hold names no tool, and its
// failures stay apart all the same.
func TestFailureRepeatsWithNoToolStayApart(t *testing.T) {
	in := func(id string, f Signal) SessionObservations {
		so := session(id, "2026-11-01")
		so.Prompts, so.Failures = 1, []Signal{f}
		return so
	}
	git := Signal{Input: "Exit code 128 fatal: not a git repository (or any of the parent directories): .git"}
	npm := Signal{Input: "Exit code 1 npm error Missing script: \"lint\""}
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
