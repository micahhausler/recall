package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/store"
)

// loop is the Env the loop's steps run with; built per call so tests can
// keep changing e.
func (e *archiveEnv) loop() *loop.Env {
	return &loop.Env{
		Home: e.home, Settings: e.settings, Harnesses: e.harnesses, Clock: e.clk,
		OpenStore: func(ctx context.Context) (store.Store, error) {
			st, _, err := openStore(ctx, e)
			return st, err
		},
		NewRunner: e.newRunner, NewEditor: e.newEditor, Publisher: e.publisher, Credentials: e.credentials,
		Out: os.Stdout, Log: os.Stderr, Report: func(ev loop.Event) { printEvent(os.Stdout, os.Stderr, e.home, ev) }, NoOwnerEvidence: e.noOwnerEvidence,
		Locked: e.locked,
	}
}

// stepPrefix is the [done/total] prefix of a session's line.
func stepPrefix(done, total int) string {
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("[%d/%d] ", done, total)
}

// printEvent prints the line recall shows for ev; paths under home print
// with ~.
func printEvent(out, errw io.Writer, home string, ev loop.Event) {
	switch ev := ev.(type) {
	case loop.LedgerLocal:
		fmt.Fprintf(errw, "recall: warning: couldn't read the rule ledger from the store (%s); using this machine's copy\n", scrubOut(ev.Err.Error()))
	case loop.SessionSkipped:
		fmt.Fprintf(errw, "recall: %s: %v (skipped)\n", ev.Name, ev.Err)
	case loop.ArchiveReading:
		fmt.Fprintf(errw, "recall: reading %s\n", ev.Key)
	case loop.UndatedSkipped:
		fmt.Fprintf(errw, "recall: warning: %d session(s) whose events carry no timestamps were skipped, since a bounded window can't place them; `recall observe --since all` reads them\n", ev.N)
	case loop.SessionObserved:
		note := ""
		if p := ev.Partial; p != nil {
			note = fmt.Sprintf("; %s: read the first %d of %d prompts", p.Reason, p.Prompts, p.Of)
		}
		fmt.Fprintf(out, "%sobserved %s: %d observation(s), %d rule hit(s) (%s%s)\n",
			stepPrefix(ev.Done, ev.Total), ev.Label, ev.Observations, ev.Hits, ev.Usage, note)
	case loop.SessionJudged:
		fmt.Fprintf(out, "%sjudged %s: %d rule hit(s) (%s)\n", stepPrefix(ev.Done, ev.Total), ev.Label, ev.Hits, ev.Usage)
	case loop.SessionFailed:
		fmt.Fprintf(errw, "recall: %v (failed)\n", ev.Err)
	case loop.SessionHeld:
		fmt.Fprintf(errw, "recall: %s: failed to map on %d passes, skipped until it changes: %s\n", ev.Label, ev.Tries, ev.Err)
	case loop.FailuresUnread:
		verb := "read"
		if ev.Write {
			verb = "save"
		}
		fmt.Fprintf(errw, "recall: warning: couldn't %s the failing sessions: %s\n", verb, scrubOut(ev.Err.Error()))
	case loop.FailStreak:
		fmt.Fprintf(errw, "recall: %d sessions failed in a row; stopping\n", ev.N)
	case loop.NotesStored:
		fmt.Fprintf(out, "memory: %d native note(s) read, %d new or changed\n", ev.Read, ev.Changed)
	case loop.EvidenceFailed:
		fmt.Fprintf(errw, "recall: warning: evidence %s: %v\n", ev.Source, ev.Err)
	case loop.EvidenceStored:
		fmt.Fprintf(out, "evidence %s: %d item(s) read, %d new or changed pull request(s)\n", ev.Source, ev.Items, ev.Changed)
	case loop.ObserveTotals:
		printObserveTotals(out, ev.Result)
	case loop.HostUnobserved:
		fmt.Fprintf(errw, "recall: warning: %s archived %s sessions in the last %d days but has no observations; "+
			"run `recall observe` there, or `recall observe --archives` here\n", ev.Host, ev.Harness, ev.Days)
	case loop.StoreDown:
		fmt.Fprintf(errw, "recall: warning: the store didn't answer (%s); read and wrote only this machine's copy\n", scrubOut(ev.Err.Error()))
	case loop.ObjectsWaiting:
		fmt.Fprintf(out, "observe: %d objects wait; run `recall sync` to upload them\n", ev.N)
	case loop.WouldObserve:
		fmt.Fprintf(out, "would map %s (%d events)\n", ev.Label, ev.Events)
	case loop.WouldJudge:
		fmt.Fprintf(out, "would judge %s against rules it hasn't seen (%d events)\n", ev.Label, ev.Events)
	case loop.DryRunNotes:
		fmt.Fprintf(out, "observe --dry-run: %d native memory note(s) would be read, with no model call\n", ev.N)
	case loop.DryRunEvidence:
		fmt.Fprintf(out, "observe --dry-run: evidence source(s) %s would be read, with no model call\n", strings.Join(ev.Sources, ", "))
	case loop.DryRunTotals:
		fmt.Fprintf(out, "observe --dry-run: %d session(s) would be observed and %d judged against rules they haven't seen; %d are cached or have no prompts\n",
			ev.Observed, ev.Judged, ev.Cached)
	case loop.NotProposer:
		note := "it recorded no proposal the store ledger lacks"
		if ev.ReviewsErr != nil {
			note = fmt.Sprintf("writing this run's proposals for the proposing machine failed (%v); they stay on this host's local ledger until a later run writes them", ev.ReviewsErr)
		} else if ev.ReviewsKey != "" {
			note = fmt.Sprintf("proposals recorded by this run were written to %s, and the proposing machine folds them into the shared ledger at its next sync", ev.ReviewsKey)
		}
		fmt.Fprintf(errw, "recall: note: %s is this store's proposing machine and this machine is %s, so this host didn't write the store ledger; %s; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", ev.Claim, ev.Host, note, ev.Claim)
	case loop.ObservedUndated:
		fmt.Fprintf(errw, "recall: warning: %d session(s) were mapped before observations carried the session's own time, "+
			"so their evidence is dated by the day they were observed; `recall observe --since all` reads them again\n", ev.N)
	case loop.RulesSynced:
		fmt.Fprintf(out, "ledger %s: %d rule(s), %d added, %d removed, %d reworded, %d moved\n",
			tilde(ev.Path, home), ev.Rules, ev.Added, ev.Removed, ev.Reworded, ev.Moved)
	case loop.ClaimUnreadable:
		fmt.Fprintf(errw, "recall: warning: couldn't read which machine proposes for this store (%v); proposing anyway\n", ev.Err)
	case loop.Reduced:
		fmt.Fprintf(out, "proposals: %s (input beside it) (%s)\n", tilde(ev.Proposals, home), ev.Usage)
	case loop.AlreadyApplied:
		fmt.Fprintf(out, "apply: %s is already applied\n", tilde(ev.Dir, home))
	case loop.Planned:
		for _, r := range ev.Plan.Routes {
			if r.Skip != "" {
				fmt.Fprintf(out, "skip %s: %s: %s\n", r.Kind, r.Title, r.Skip)
			} else {
				fmt.Fprintf(out, "apply %s: %s\n", r.Kind, r.Title)
			}
		}
	case loop.WouldStage:
		fmt.Fprintf(out, "would stage %s on branch %s at %s\n", tilde(ev.Repo, home), ev.Branch, tilde(ev.Worktree, home))
	case loop.NothingToApply:
		fmt.Fprintln(out, "apply: nothing to apply")
	case loop.LedgerSaveFailed:
		fmt.Fprintf(errw, "recall: saving the review ledger: %v\n", ev.Err)
	case loop.Applied:
		printApplied(out, errw, home, ev)
	case loop.Unplaced:
		fmt.Fprintf(out, "apply: %s\n", unplacedText(ev, home))
	case loop.ReviewCheckFailed:
		fmt.Fprintf(errw, "recall: warning: checking proposals: %v\n", ev.Err)
	case loop.ReviewsDecided:
		fmt.Fprintf(out, "proposals: %d decided since the last check\n", ev.N)
	case loop.NoProposals:
		fmt.Fprintln(out, "run: no proposals this time")
	case loop.ReviewsNotRefreshed:
		fmt.Fprintf(errw, "recall: note: another recall run holds %s, so this lists this machine's copy without checking for new verdicts\n", tilde(ev.Lock, home))
	default:
		fmt.Fprintf(errw, "recall: unhandled event %T\n", ev)
	}
}

// unplacedText names the paths that held proposals back, each cause with
// its fix.
func unplacedText(u loop.Unplaced, home string) string {
	var causes []string
	add := func(paths []string, cause, fix string) {
		if len(paths) == 0 {
			return
		}
		short := make([]string, len(paths))
		for i, p := range paths {
			short[i] = tilde(p, home)
		}
		causes = append(causes, fmt.Sprintf("%s %s (%s)", cause, strings.Join(short, ", "), fix))
	}
	add(u.NoCheckout, "no git checkout holds", "keep each in a git checkout with a commit, "+
		"point learn.targets, learn.skills, learn.bin, or learn.settings into one, or name a checkout's separate git directory in review.repos")
	add(u.Untracked, "git doesn't track", "commit each to its repo, or point its learn key at a file git tracks")
	return fmt.Sprintf("%d %s held back: %s", u.Proposals, plural(u.Proposals, "proposal", "proposals"), strings.Join(causes, "; "))
}

// printObserveTotals prints the observe line: counts and model usage.
func printObserveTotals(out io.Writer, r loop.ObserveResult) {
	fmt.Fprintf(out, "observe: %d observed, %d cached", r.Observed, r.Cached)
	if r.Judged > 0 {
		fmt.Fprintf(out, ", %d judged against rules they hadn't seen", r.Judged)
	}
	if r.Skipped > 0 {
		fmt.Fprintf(out, ", %d skipped", r.Skipped)
	}
	if r.Partial > 0 {
		fmt.Fprintf(out, ", %d partly read after a refusal", r.Partial)
	}
	if r.Held > 0 {
		fmt.Fprintf(out, ", %d held for failing", r.Held)
	}
	if r.Failed > 0 {
		fmt.Fprintf(out, ", %d failed", r.Failed)
	}
	if !r.Usage.Zero() {
		fmt.Fprintf(out, " (%s)", r.Usage)
	}
	fmt.Fprintln(out)
}

// printApplied prints each outcome and change but the held ones Planned
// printed, then the apply line.
func printApplied(out, errw io.Writer, home string, ev loop.Applied) {
	for _, o := range ev.Result.Outcomes {
		if !o.Applied && !ev.Held[o.Route] {
			fmt.Fprintf(out, "not applied %s: %s: %s\n", o.Kind, o.Title, o.Detail)
		}
	}
	for _, l := range ev.Result.Changes {
		if l.Error != "" {
			fmt.Fprintf(errw, "recall: %s: %s\n", tilde(l.Repo, home), l.Error)
			continue
		}
		fmt.Fprintf(out, "%s: %s\n", tilde(l.Repo, home), l.Where)
	}
	if ev.Plan.Ready() > 0 {
		fmt.Fprintf(out, "apply: %d change(s) for review (%s)\n", len(ev.Result.Changes), ev.Result.Usage)
	}
}
