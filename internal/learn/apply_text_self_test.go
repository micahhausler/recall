package learn

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/review"
)

// A session that opens with text mode's apply input is recall's own run,
// whichever marker the run picked.
func TestTextModeApplyInputIsSelfAuthored(t *testing.T) {
	for name, tc := range map[string]struct{ live, marker string }{
		"the default marker":  {"- one\n", defaultMarker},
		"a renumbered marker": {"- one\n- Start each block with " + defaultMarker + ".\n", "%%recall-file-2%%"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			isolateGit(t)
			base := review.Resolve(t.TempDir())
			repo := liveRepo(t, base, "ctx", map[string]string{"a.md": tc.live})
			run := filepath.Join(base, "state", "2026-11-11")
			writeFile(t, filepath.Join(run, "proposals.md"), "## Proposals\n\n"+
				"### add: Branch first\n- target: "+filepath.Join(repo, "a.md")+"\n- rule: Branch before committing.\n")
			var input string
			a := &Applier{Layout: testLayout, Publisher: &review.Fake{}, Home: base,
				Targets: []string{filepath.Join(repo, "a.md")},
				Bin:     filepath.Join(repo, "bin"), Skills: filepath.Join(repo, "skills"),
				Clock:  &clock.Fake{T: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
				Ledger: &Ledger{},
				Runner: runnerFunc(func(in string) (string, error) {
					input = in
					return "", errors.New("stop") // only the input is read
				})}
			plan, err := a.Plan(ctx, run)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Run(ctx, plan); err == nil {
				t.Fatal("run succeeded")
			}
			if !strings.Contains(input, tc.marker+" BEGIN") {
				t.Fatalf("the input doesn't use the marker %s", tc.marker)
			}
			if !selfAuthored([]events.Event{{Kind: events.UserPrompt, Text: input}}) {
				t.Error("a session that opens with the text-mode apply input reads as the owner's")
			}
		})
	}
	// The shared head leaves a prompt the owner typed alone.
	if selfAuthored([]events.Event{{Kind: events.UserPrompt, Text: "Apply last night's proposals."}}) {
		t.Error("an owner's prompt reads as one of recall's own runs")
	}
}
