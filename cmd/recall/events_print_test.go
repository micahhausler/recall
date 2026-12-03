package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/model"
)

var (
	use  = model.Usage{InputTokens: 1000, OutputTokens: 50}
	boom = errors.New("boom")
)

// printEventCases has a line for every Event type.
var printEventCases = []struct {
	ev             Event
	stdout, stderr string
}{
	{ev: LedgerLocal{Err: boom}, stderr: "recall: warning: couldn't read the rule ledger from the store (boom); using this machine's copy\n"},
	{ev: SessionSkipped{Name: "claude/s1 @laptop-a", Err: boom}, stderr: "recall: claude/s1 @laptop-a: boom (skipped)\n"},
	{ev: ArchiveReading{Key: "claude/laptop-a/2026-W45.tar.zst"}, stderr: "recall: reading claude/laptop-a/2026-W45.tar.zst\n"},
	{ev: UndatedSkipped{N: 2},
		stderr: "recall: warning: 2 session(s) whose events carry no timestamps were skipped, since a bounded window can't place them; `recall observe --since all` reads them\n"},
	{ev: SessionObserved{Done: 2, Total: 5, Label: "claude/s1 @laptop-a", Observations: 3, Hits: 1, Usage: use},
		stdout: "[2/5] observed claude/s1 @laptop-a: 3 observation(s), 1 rule hit(s) (1000 in, 50 out)\n"},
	{ev: SessionObserved{Label: "claude/s1 @laptop-a", Observations: 1, Usage: use,
		Partial: &learn.Partial{Prompts: 2, Of: 4, Reason: "refused"}},
		stdout: "observed claude/s1 @laptop-a: 1 observation(s), 0 rule hit(s) (1000 in, 50 out; refused: read the first 2 of 4 prompts)\n"},
	{ev: SessionJudged{Done: 1, Total: 3, Label: "claude/s1 @laptop-a", Hits: 2, Usage: use},
		stdout: "[1/3] judged claude/s1 @laptop-a: 2 rule hit(s) (1000 in, 50 out)\n"},
	{ev: SessionFailed{Err: fmt.Errorf("claude/s1: %w", boom)}, stderr: "recall: claude/s1: boom (failed)\n"},
	{ev: FailStreak{N: 3}, stderr: "recall: 3 sessions failed in a row; stopping\n"},
	{ev: NotesStored{Read: 4, Changed: 1}, stdout: "memory: 4 native note(s) read, 1 new or changed\n"},
	{ev: EvidenceFailed{Source: "github", Err: boom}, stderr: "recall: warning: evidence github: boom\n"},
	{ev: EvidenceStored{Source: "github", Items: 5, Changed: 2}, stdout: "evidence github: 5 item(s) read, 2 new or changed pull request(s)\n"},
	{ev: ObserveTotals{Result: ObserveResult{Observed: 2, Cached: 3}}, stdout: "observe: 2 observed, 3 cached\n"},
	{ev: ObserveTotals{Result: ObserveResult{Observed: 2, Cached: 3, Judged: 1, Skipped: 1, Partial: 1, Failed: 1, Usage: use}},
		stdout: "observe: 2 observed, 3 cached, 1 judged against rules they hadn't seen, 1 skipped, 1 partly read after a refusal, 1 failed (1000 in, 50 out)\n"},
	{ev: HostUnobserved{Host: "laptop-b", Harness: "claude", Days: 14},
		stderr: "recall: warning: laptop-b archived claude sessions in the last 14 days but has no observations; run `recall observe` there, or `recall observe --archives` here\n"},
	{ev: StoreDown{Err: boom}, stderr: "recall: warning: the store didn't answer (boom); read and wrote only this machine's copy\n"},
	{ev: ObjectsWaiting{N: 7}, stdout: "observe: 7 objects wait; run `recall sync` to upload them\n"},
	{ev: WouldObserve{Label: "claude/s1 @laptop-a", Events: 9}, stdout: "would map claude/s1 @laptop-a (9 events)\n"},
	{ev: WouldJudge{Label: "claude/s1 @laptop-a", Events: 9}, stdout: "would judge claude/s1 @laptop-a against rules it hasn't seen (9 events)\n"},
	{ev: DryRunNotes{N: 2}, stdout: "observe --dry-run: 2 native memory note(s) would be read, with no model call\n"},
	{ev: DryRunEvidence{Sources: []string{"github", "other"}}, stdout: "observe --dry-run: evidence source(s) github, other would be read, with no model call\n"},
	{ev: DryRunTotals{Observed: 1, Judged: 2, Cached: 3},
		stdout: "observe --dry-run: 1 session(s) would be observed and 2 judged against rules they haven't seen; 3 are cached or have no prompts\n"},
}

func TestPrintEvent(t *testing.T) {
	for _, c := range printEventCases {
		var out, errw bytes.Buffer
		printEvent(&out, &errw, c.ev)
		if out.String() != c.stdout || errw.String() != c.stderr {
			t.Errorf("%T: stdout %q, stderr %q; want %q, %q", c.ev, out.String(), errw.String(), c.stdout, c.stderr)
		}
	}
}

// Every type with an event method has a case in printEventCases.
func TestPrintEventCoversEveryEvent(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, c := range printEventCases {
		covered[reflect.TypeOf(c.ev).Name()] = true
	}
	n := 0
	for _, f := range pkgs["main"].Files {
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
	printEvent(&out, &errw, nil)
	if out.String() != "" || errw.String() != "recall: unhandled event <nil>\n" {
		t.Errorf("unhandled event: stdout %q, stderr %q", out.String(), errw.String())
	}
}

// Workers report each session under the pass's lock, so Done counts up.
func TestExecuteReportsSessionsInOrder(t *testing.T) {
	sessions := map[string]string{}
	for i := range 8 {
		sessions[fmt.Sprintf("sess-%d", i)] = fmt.Sprintf("run go vet before you say it's done, take %d", i)
	}
	newInitHome(t, sessions)
	env, err := initEnv()
	if err != nil {
		t.Fatal(err)
	}
	env.settings.Learn.ObserveWorkers = 4
	fake := &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}
	env.runner = fake
	ctx := context.Background()
	cutoff, _ := parseSince("30d", env.clk.Now())
	le := env.loop()
	var done []int
	le.Report = func(ev Event) {
		if o, ok := ev.(SessionObserved); ok {
			done = append(done, o.Done)
		}
	}
	p, err := PlanObserve(ctx, le, ObserveOptions{Runner: fake, Since: cutoff})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Execute(ctx, nil)
	if err != nil || res.Observed != 8 {
		t.Fatalf("Execute = %+v, %v; want 8 observed", res, err)
	}
	if len(done) != 8 {
		t.Fatalf("SessionObserved events = %v, want 8", done)
	}
	for i, d := range done {
		if d != i+1 {
			t.Errorf("Done = %v, want 1 through 8 in order", done)
			break
		}
	}
}
