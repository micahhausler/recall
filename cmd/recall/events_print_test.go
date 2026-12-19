package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
)

var (
	use       = model.Usage{InputTokens: 1000, OutputTokens: 50}
	boom      = errors.New("boom")
	printHome = "/home/you"
	printPlan = &learn.Plan{Routes: []learn.Route{
		{ID: "r1", Proposal: learn.Proposal{Kind: "add", Title: "Run the tests"}},
		{ID: "r2", Proposal: learn.Proposal{Kind: "add", Title: "Use tabs"}, Skip: "held"},
	}}
)

// printEventCases has a line for every Event type.
var printEventCases = []struct {
	ev             loop.Event
	stdout, stderr string
}{
	{ev: loop.LedgerLocal{Err: boom}, stderr: "recall: warning: couldn't read the rule ledger from the store (boom); using this machine's copy\n"},
	{ev: loop.SessionSkipped{Name: "claude/s1 @laptop-a", Err: boom}, stderr: "recall: claude/s1 @laptop-a: boom (skipped)\n"},
	{ev: loop.ArchiveReading{Key: "claude/laptop-a/2026-W45.tar.zst"}, stderr: "recall: reading claude/laptop-a/2026-W45.tar.zst\n"},
	{ev: loop.UndatedSkipped{N: 2},
		stderr: "recall: warning: 2 session(s) whose events carry no timestamps were skipped, since a bounded window can't place them; `recall observe --since all` reads them\n"},
	{ev: loop.SessionObserved{Done: 2, Total: 5, Label: "claude/s1 @laptop-a", Observations: 3, Hits: 1, Usage: use},
		stdout: "[2/5] observed claude/s1 @laptop-a: 3 observation(s), 1 rule hit(s) (1000 in, 50 out)\n"},
	{ev: loop.SessionObserved{Label: "claude/s1 @laptop-a", Observations: 1, Usage: use,
		Partial: &learn.Partial{Prompts: 2, Of: 4, Reason: "refused"}},
		stdout: "observed claude/s1 @laptop-a: 1 observation(s), 0 rule hit(s) (1000 in, 50 out; refused: read the first 2 of 4 prompts)\n"},
	{ev: loop.SessionObserved{Label: "claude/s1 @laptop-a", Observations: 1, Usage: model.Usage{InputTokens: 1000, OutputTokens: 50, Credits: 0.25}},
		stdout: "observed claude/s1 @laptop-a: 1 observation(s), 0 rule hit(s) (1000 in, 50 out, 0.25 credits)\n"},
	{ev: loop.SessionJudged{Done: 1, Total: 3, Label: "claude/s1 @laptop-a", Hits: 2, Usage: use},
		stdout: "[1/3] judged claude/s1 @laptop-a: 2 rule hit(s) (1000 in, 50 out)\n"},
	{ev: loop.SessionFailed{Err: fmt.Errorf("claude/s1: %w", boom)}, stderr: "recall: claude/s1: boom (failed)\n"},
	{ev: loop.FailStreak{N: 3}, stderr: "recall: 3 sessions failed in a row; stopping\n"},
	{ev: loop.FailuresUnread{Err: errors.New("bad json")}, stderr: "recall: warning: couldn't read the failing sessions: bad json\n"},
	{ev: loop.SessionHeld{Label: "claude/s1 @laptop-a", Tries: 3, Err: "boom"}, stderr: "recall: claude/s1 @laptop-a: failed to map on 3 passes, skipped until it changes: boom\n"},
	{ev: loop.NotesStored{Read: 4, Changed: 1}, stdout: "memory: 4 native note(s) read, 1 new or changed\n"},
	{ev: loop.EvidenceFailed{Source: "github", Err: boom}, stderr: "recall: warning: evidence github: boom\n"},
	{ev: loop.EvidenceStored{Source: "github", Items: 5, Changed: 2}, stdout: "evidence github: 5 item(s) read, 2 new or changed pull request(s)\n"},
	{ev: loop.ObserveTotals{Result: loop.ObserveResult{Observed: 2, Cached: 3}}, stdout: "observe: 2 observed, 3 cached\n"},
	{ev: loop.ObserveTotals{Result: loop.ObserveResult{Observed: 2, Cached: 3, Judged: 1, Skipped: 1, Partial: 1, Failed: 1, Usage: use}},
		stdout: "observe: 2 observed, 3 cached, 1 judged against rules they hadn't seen, 1 skipped, 1 partly read after a refusal, 1 failed (1000 in, 50 out)\n"},
	{ev: loop.HostUnobserved{Host: "laptop-b", Harness: "claude", Days: 14},
		stderr: "recall: warning: laptop-b archived claude sessions in the last 14 days but has no observations; run `recall observe` there, or `recall observe --archives` here\n"},
	{ev: loop.StoreDown{Err: boom}, stderr: "recall: warning: the store didn't answer (boom); read and wrote only this machine's copy\n"},
	{ev: loop.ObjectsWaiting{N: 7}, stdout: "observe: 7 objects wait; run `recall sync` to upload them\n"},
	{ev: loop.WouldObserve{Label: "claude/s1 @laptop-a", Events: 9}, stdout: "would map claude/s1 @laptop-a (9 events)\n"},
	{ev: loop.WouldJudge{Label: "claude/s1 @laptop-a", Events: 9}, stdout: "would judge claude/s1 @laptop-a against rules it hasn't seen (9 events)\n"},
	{ev: loop.DryRunNotes{N: 2}, stdout: "observe --dry-run: 2 native memory note(s) would be read, with no model call\n"},
	{ev: loop.DryRunEvidence{Sources: []string{"github", "other"}}, stdout: "observe --dry-run: evidence source(s) github, other would be read, with no model call\n"},
	{ev: loop.DryRunTotals{Observed: 1, Judged: 2, Cached: 3},
		stdout: "observe --dry-run: 1 session(s) would be observed and 2 judged against rules they haven't seen; 3 are cached or have no prompts\n"},
	{ev: loop.NotProposer{Claim: "laptop-b", Host: "laptop-a"},
		stderr: "recall: note: laptop-b is this store's proposing machine and this machine is laptop-a, so this host didn't write the store ledger; " +
			"it recorded no proposal the store ledger lacks; if laptop-b is gone, `recall init --claim` moves the claim here\n"},
	{ev: loop.NotProposer{Claim: "laptop-b", Host: "laptop-a", ReviewsKey: "learn/reviews/laptop-a.json"},
		stderr: "recall: note: laptop-b is this store's proposing machine and this machine is laptop-a, so this host didn't write the store ledger; " +
			"proposals recorded by this run were written to learn/reviews/laptop-a.json, and the proposing machine folds them into the shared ledger at its next sync; " +
			"if laptop-b is gone, `recall init --claim` moves the claim here\n"},
	{ev: loop.NotProposer{Claim: "laptop-b", Host: "laptop-a", ReviewsErr: boom},
		stderr: "recall: note: laptop-b is this store's proposing machine and this machine is laptop-a, so this host didn't write the store ledger; " +
			"writing this run's proposals for the proposing machine failed (boom); they stay on this host's local ledger until a later run writes them; " +
			"if laptop-b is gone, `recall init --claim` moves the claim here\n"},
	{ev: loop.ObservedUndated{N: 2},
		stderr: "recall: warning: 2 session(s) were mapped before observations carried the session's own time, " +
			"so their evidence is dated by the day they were observed; `recall observe --since all` reads them again\n"},
	{ev: loop.RulesSynced{Path: printHome + "/.local/state/recall/ledger.json", Rules: 5, Added: 1, Removed: 2, Reworded: 3, Moved: 4},
		stdout: "ledger ~/.local/state/recall/ledger.json: 5 rule(s), 1 added, 2 removed, 3 reworded, 4 moved\n"},
	{ev: loop.ClaimUnreadable{Err: boom}, stderr: "recall: warning: couldn't read which machine proposes for this store (boom); proposing anyway\n"},
	{ev: loop.Reduced{Proposals: printHome + "/runs/proposals.md", Usage: use}, stdout: "proposals: ~/runs/proposals.md (input beside it) (1000 in, 50 out)\n"},
	{ev: loop.AlreadyApplied{Dir: printHome + "/runs/2026-11-18"}, stdout: "apply: ~/runs/2026-11-18 is already applied\n"},
	{ev: loop.Planned{Plan: printPlan}, stdout: "apply add: Run the tests\nskip add: Use tabs: held\n"},
	{ev: loop.WouldStage{Repo: printHome + "/src/app", Branch: "learn-2026-11-18", Worktree: printHome + "/wt/app"},
		stdout: "would stage ~/src/app on branch learn-2026-11-18 at ~/wt/app\n"},
	{ev: loop.NothingToApply{}, stdout: "apply: nothing to apply\n"},
	{ev: loop.LedgerSaveFailed{Err: boom}, stderr: "recall: saving the review ledger: boom\n"},
	{ev: loop.Applied{Plan: printPlan, Held: map[string]bool{"r2": true}, Result: &learn.ApplyResult{
		Outcomes: []learn.Outcome{{Kind: "add", Title: "Use tabs", Route: "r2", Detail: "held"}, {Kind: "add", Title: "Run lint", Route: "r3", Detail: "no edit"}},
		Changes:  []learn.Landed{{Repo: printHome + "/src/app", Where: "https://example.com/pr/1"}, {Repo: printHome + "/src/lib", Error: "push failed"}},
		Usage:    use,
	}},
		stdout: "not applied add: Run lint: no edit\n~/src/app: https://example.com/pr/1\napply: 2 change(s) for review (1000 in, 50 out)\n",
		stderr: "recall: ~/src/lib: push failed\n"},
	{ev: loop.Unplaced{Proposals: 1, NoCheckout: []string{printHome + "/bin/vet"}},
		stdout: "apply: 1 proposal held back: no git checkout holds ~/bin/vet (keep each in a git checkout with a commit, " +
			"point learn.targets, learn.skills, learn.bin, or learn.settings into one, or name a checkout's separate git directory in review.repos)\n"},
	{ev: loop.Unplaced{Proposals: 1, Untracked: []string{printHome + "/CLAUDE.md"}},
		stdout: "apply: 1 proposal held back: git doesn't track ~/CLAUDE.md (commit each to its repo, or point its learn key at a file git tracks)\n"},
	{ev: loop.Unplaced{Proposals: 4, NoCheckout: []string{printHome + "/bin/vet", "/srv/skills/vet/SKILL.md"}, Untracked: []string{printHome + "/CLAUDE.md"}},
		stdout: "apply: 4 proposals held back: no git checkout holds ~/bin/vet, /srv/skills/vet/SKILL.md (keep each in a git checkout with a commit, " +
			"point learn.targets, learn.skills, learn.bin, or learn.settings into one, or name a checkout's separate git directory in review.repos); " +
			"git doesn't track ~/CLAUDE.md (commit each to its repo, or point its learn key at a file git tracks)\n"},
	{ev: loop.ReviewCheckFailed{Err: boom}, stderr: "recall: warning: checking proposals: boom\n"},
	{ev: loop.ReviewsDecided{N: 2}, stdout: "proposals: 2 decided since the last check\n"},
	{ev: loop.NoProposals{}, stdout: "run: no proposals this time\n"},
	{ev: loop.ReviewsNotRefreshed{Lock: "/home/you/.local/state/recall/hook.lock"},
		stderr: "recall: note: another recall run holds ~/.local/state/recall/hook.lock, so this lists this machine's copy without checking for new verdicts\n"},
}

func TestPrintEvent(t *testing.T) {
	for _, c := range printEventCases {
		var out, errw bytes.Buffer
		printEvent(&out, &errw, printHome, c.ev)
		if out.String() != c.stdout || errw.String() != c.stderr {
			t.Errorf("%T: stdout %q, stderr %q; want %q, %q", c.ev, out.String(), errw.String(), c.stdout, c.stderr)
		}
	}
}

// Every type with an event method has a case in printEventCases.
func TestPrintEventCoversEveryEvent(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, filepath.Join("..", "..", "internal", "loop"), func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, c := range printEventCases {
		covered[reflect.TypeOf(c.ev).Name()] = true
	}
	n := 0
	for _, f := range pkgs["loop"].Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "event" || fn.Recv == nil {
				continue
			}
			n++
			if id, ok := fn.Recv.List[0].Type.(*ast.Ident); ok && !covered[id.Name] {
				t.Errorf("%s has no case in printEventCases", id.Name)
			}
		}
	}
	if n == 0 {
		t.Fatal("found no event types")
	}
	var out, errw bytes.Buffer
	printEvent(&out, &errw, printHome, nil)
	if out.String() != "" || errw.String() != "recall: unhandled event <nil>\n" {
		t.Errorf("unhandled event: stdout %q, stderr %q", out.String(), errw.String())
	}
}
