package learn

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/version"
)

// Reducer runs the weekly pass: observations + rules + aging in, proposals
// out. Proposals are written for review, never applied to live files.
type Reducer struct {
	// Gates are the checks and config the reduce shares with the apply: the
	// targets, repos, budget, evidence requirements, and the ledger, whose
	// rules and reviews the checks read.
	Gates
	Runner model.Runner
	Model  string
	// Effort is the level the reduce model runs at; empty for the harness
	// default.
	Effort string
	// RetireDays is the aging window, default 90.
	RetireDays int
	// WindowDays is how far back the reduce reads observations (--window
	// 365d); 0 reads RetireDays back. AllWindow reads every observation
	// (--window all). Neither moves retirement, which always uses RetireDays.
	WindowDays int
	AllWindow  bool
	Clock      clock.Clock
	Out        io.Writer
	// OwnerInstructions are the owner's extension text for the reduce
	// (extensions.learn-reduce), appended to its input when set.
	OwnerInstructions string
	// Redact, when set (archive-chats.redact), redacts the observation text
	// and quotes the input shows.
	Redact bool
	// Replay, when set (learn.replay), replays the moment that earned each
	// add before it is proposed, and replays outgrown rules' moments
	// without them; nil leaves replays off.
	Replay *Replayer
	// Candidates is the candidate ledger; the reduce adds the window's new
	// candidates to it and records which ones its proposals cited. Nil
	// starts an empty one.
	Candidates *CandidateLedger
	// OpenCandidates is how many open candidates the last Run gave the
	// model. A run that read none did nothing a later run can't redo.
	OpenCandidates int
	// loads counts the window's sessions that load each scope's targets:
	// "" for the global ones, a repo's root for its own.
	loads map[string]int
}

// size says what a target costs and, with a budget, how much of it is
// used.
func (r *Reducer) size(path string) string {
	cost := fileCost(path)
	if r.Budget > 0 {
		note := ""
		if cost >= r.Budget {
			note = "; over budget: an add here must displace a rule"
		}
		return fmt.Sprintf(" (about %d of %d tokens%s)", cost, r.Budget, note)
	}
	if cost == 0 {
		return ""
	}
	return fmt.Sprintf(" (about %d tokens)", cost)
}

// clusters groups the window's observations into candidates and returns the
// ones the reduce should see, and how many were held back as already used.
func (r *Reducer) clusters(window []SessionObservations) (open []Cluster, used int) {
	if r.Candidates == nil {
		r.Candidates = &CandidateLedger{}
	}
	now := r.Clock.Now()
	cutoff := r.windowCutoff(now)
	// How many of the window's sessions load each target: every one for a
	// global file, and a repo's own for that repo's files.
	r.loads = map[string]int{}
	for _, so := range window {
		if so.Prompts == 0 || so.Day() < cutoff {
			continue
		}
		r.loads[""]++
		for i := range r.Repos {
			if r.Repos[i].holds(so.Scope.Key(), r.Home) {
				r.loads[r.Repos[i].scopeID()]++
			}
		}
	}
	all := r.Candidates.Cluster(withRepeats(window, cutoff, r.RepeatEvidenceSessions), cutoff, now.Format("2006-01-02"))
	r.Candidates.Prune(all)
	open, used = Open(all, r.reviews())
	r.addRepoNotes(repoNoteRemotes(open, r.NoteHarnesses))
	return open, used
}

func (r *Reducer) retireDays() int {
	if r.RetireDays == 0 {
		return 90
	}
	return r.RetireDays
}

// windowCutoff is the oldest session day the reduce reads observations from.
// Candidates come from this window; aging and review recency keep using
// retireDays, so widening the window retires nothing faster.
func (r *Reducer) windowCutoff(now time.Time) string {
	if r.AllWindow {
		return "" // every day compares at or after an empty cutoff
	}
	days := r.WindowDays
	if days <= 0 {
		days = r.retireDays()
	}
	return now.AddDate(0, 0, -days).Format("2006-01-02")
}

// BuildInput renders the reduce model's input from the window's observations.
func (r *Reducer) BuildInput(window []SessionObservations) string {
	open, used := r.clusters(window)
	return r.buildInput(open, used)
}

// CandidatesText is the CANDIDATES section of the reduce input alone.
func (r *Reducer) CandidatesText(window []SessionObservations) string {
	var b strings.Builder
	open, used := r.clusters(window)
	renderCandidates(&b, open, used, len(r.Readers) > 1, r.Redact)
	return b.String()
}

func (r *Reducer) buildInput(open []Cluster, used int) string {
	var b strings.Builder
	b.WriteString(reducePrompt)

	b.WriteString("\n\n# TARGETS\n\n")
	if len(r.Targets) == 0 && len(r.Repos) == 0 {
		b.WriteString("(none configured)\n")
	}
	if len(r.Repos) > 0 && len(r.Targets) > 0 {
		b.WriteString("Global, loaded in every session:\n")
	}
	for _, t := range r.Targets {
		fmt.Fprintf(&b, "- %s%s%s\n", t, r.size(t), r.loadedBy(t))
	}
	for _, repo := range r.Repos {
		if repo.RepoNote {
			continue
		}
		fmt.Fprintf(&b, "\nRepo %s, loaded only in sessions that run there:\n", repo.Name(r.Home))
		for _, f := range repo.Files {
			fmt.Fprintf(&b, "- %s%s", f.Path, r.size(f.Path))
			switch {
			case f.New:
				b.WriteString(" (doesn't exist yet; the repo has no context file)")
			case len(f.Globs) > 0:
				fmt.Fprintf(&b, " (applies to files matching %s)", strings.Join(f.Globs, ", "))
			}
			b.WriteString("\n")
		}
	}

	notes := false
	for _, repo := range r.Repos {
		if !repo.RepoNote {
			continue
		}
		if !notes {
			fmt.Fprintf(&b, "\nRepo notes, each the owner's file for one repo recall doesn't change, loaded only in %s sessions that start in that repo:\n", harnessList(r.NoteHarnesses))
			notes = true
		}
		f := repo.Files[0]
		fmt.Fprintf(&b, "- %s%s (for %s", f.Path, r.size(f.Path), repo.Remote)
		if f.New {
			b.WriteString("; doesn't exist yet")
		}
		b.WriteString(")\n")
	}

	if r.Skills != "" || r.Bin != "" {
		b.WriteString("\n# PLACES\n\n")
		if r.Skills != "" {
			fmt.Fprintf(&b, "- a new skill goes at %s/<name>/SKILL.md\n", r.Skills)
		}
		if r.Bin != "" {
			fmt.Fprintf(&b, "- a graduated script goes at %s/<name>\n", r.Bin)
		}
		if r.Settings != "" {
			fmt.Fprintf(&b, "- a graduated hook or permission rule goes in %s, added by the binary\n", r.Settings)
		}
	}

	b.WriteString("\n# CURRENT RULES\n\n")
	if len(r.Ledger.Rules) == 0 {
		b.WriteString("(none on the ledger yet)\n")
	}
	for _, rule := range r.Ledger.Rules {
		fmt.Fprintf(&b, "Rule[%s] (%s; created %s", rule.ID, rule.Target, rule.Created)
		if len(rule.Supersedes) > 0 {
			fmt.Fprintf(&b, "; reworded %s", rule.Since)
		}
		if len(rule.Models) > 0 {
			fmt.Fprintf(&b, "; earned on %s", strings.Join(rule.Models, ", "))
		}
		if rule.LastRelevant != "" {
			fmt.Fprintf(&b, "; last relevant %s", rule.LastRelevant)
		}
		if rule.LastViolated != "" {
			fmt.Fprintf(&b, "; last violated %s", rule.LastViolated)
		}
		// What the rule costs: its tokens, in every session that loads it.
		scope := ""
		if repo := repoOf(r.Repos, rule.Target); repo != nil {
			scope = repo.scopeID()
		}
		if n := r.loads[scope]; n > 0 {
			fmt.Fprintf(&b, "; about %d tokens in each of %d session(s)", tokenCost(rule.Text), n)
		}
		fmt.Fprintf(&b, "): %s\n", rule.Text)
	}

	b.WriteString("\n# CANDIDATES\n\n")
	renderCandidates(&b, open, used, len(r.Readers) > 1, r.Redact)

	retireDays := r.retireDays()
	aging := r.Ledger.Age(r.Clock.Now(), retireDays)
	b.WriteString("\n# AGING\n\n")
	if len(aging.Reword) == 0 && len(aging.Retire) == 0 {
		b.WriteString("(nothing stale or violated)\n")
	}
	for _, rule := range aging.Reword {
		fmt.Fprintf(&b, "reword Rule[%s] (last violated %s): %s\n", rule.ID, rule.LastViolated, rule.Text)
	}
	for _, rule := range aging.Retire {
		fmt.Fprintf(&b, "retire Rule[%s] (no relevance in %d days): %s\n", rule.ID, retireDays, rule.Text)
	}

	cutoff := r.Clock.Now().AddDate(0, 0, -retireDays).Format("2006-01-02")
	var shown []string
	for _, rv := range r.reviews() {
		rule := strings.Join(strings.Fields(rv.Rule), " ")
		switch {
		case rv.Verdict == review.Pending:
			shown = append(shown, fmt.Sprintf("- pending since %s: %s: %s: %s", rv.Proposed, rv.Kind, rv.Title, rule))
		case rv.Verdict == review.Closed && rv.Decided >= cutoff:
			shown = append(shown, fmt.Sprintf("- rejected %s: %s: %s: %s", rv.Decided, rv.Kind, rv.Title, rule))
		}
	}
	if len(shown) > 0 {
		b.WriteString("\n# REVIEWS\n\n")
		b.WriteString(strings.Join(shown, "\n") + "\n")
	}

	if strings.TrimSpace(r.OwnerInstructions) != "" {
		b.WriteString("\n# OWNER INSTRUCTIONS\n\n")
		b.WriteString(strings.TrimRight(r.OwnerInstructions, "\n") + "\n")
	}

	b.WriteString("\n# TAKEN NAMES\n\n")
	if len(r.Taken) == 0 {
		b.WriteString("(unknown)\n")
	} else {
		b.WriteString(strings.Join(r.Taken, ", ") + "\n")
	}
	return b.String()
}

// Run writes proposals.md (the model's output) and input.md (what it saw)
// into outDir, so a review has both, and reports what the call cost.
func (r *Reducer) Run(ctx context.Context, window []SessionObservations, outDir string) (string, model.Usage, error) {
	open, used := r.clusters(window)
	r.OpenCandidates = len(open)
	input := r.buildInput(open, used)
	out, usage, err := r.Runner.Run(ctx, model.Call{Model: r.Model, Effort: r.Effort}, input)
	if err != nil {
		return "", usage, err
	}
	run := ReduceRecord{Model: r.Model, Effort: r.Effort, ModelID: usage.ModelID, RecallVersion: version.Version}
	// The reduce cites candidates; spell out the sessions behind each, and
	// mark the cited candidates as used.
	out = ExpandEvidence(out, open)
	date := filepath.Base(outDir)
	if !datePattern.MatchString(date) {
		date = r.Clock.Now().Format("2006-01-02") // the date an apply of this run records
	}
	props := ParseProposals(out)
	r.Candidates.Cite(props, date)
	// A proposal may start a repo's notes the input didn't list; the
	// checks below judge it as the apply will.
	r.addProposedRepoNotes(props, r.norm)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", usage, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "input.md"), []byte(input), 0o644); err != nil {
		return "", usage, err
	}
	evidence := runEvidence(open)
	if err := evidence.save(outDir); err != nil {
		return "", usage, err
	}
	out, held := r.annotate(out, props, evidence)
	if r.Replay != nil {
		// Replay each add that is still going ahead: the moment that earned
		// it, with and without the rule. Then the ablation: each rule earned
		// only on models no recent session ran is replayed without it, and
		// one the current model follows unprompted gets a retire proposal.
		recs := r.Replay.AddReplays(ctx, props, open, held, r.norm)
		// A retire the owner already has, or already refused, isn't replayed again.
		outgrown := slices.DeleteFunc(r.Ledger.Outgrown(WindowModels(window, r.Clock.Now())), func(rule Rule) bool {
			return r.reviewed(Proposal{Kind: "retire", Title: ablationTitle(rule), Rule: rule.Text}) != ""
		})
		blocks, abl := r.Replay.Ablation(ctx, outgrown, window)
		recs = append(recs, abl...)
		var lines []string
		for _, rec := range recs {
			if rec.Held != "" {
				lines = append(lines, fmt.Sprintf("- %q: %s; the apply holds it back.", rec.Title, rec.Held))
			}
		}
		if len(lines) > 0 {
			out += "\n## Replay\n\n" + strings.Join(lines, "\n") + "\n"
			if r.Out != nil {
				fmt.Fprintf(r.Out, "warning: %d proposal(s) held back by replay\n", len(lines))
			}
		}
		if len(blocks) > 0 {
			out += "\n## Proposals\n\nThe binary adds these from replays (learn.replay):\n\n" + strings.Join(blocks, "\n")
		}
		if len(recs) > 0 {
			if err := saveReplays(outDir, recs); err != nil {
				return "", usage, err
			}
		}
		usage = usage.Add(r.Replay.Usage)
	}
	if r.Replay != nil {
		run.ReplayModel, run.ReplayEffort, run.ReplayModelID = r.Replay.Model, r.Replay.Effort, r.Replay.Usage.ModelID
	}
	if err := run.save(outDir); err != nil {
		return "", usage, err
	}
	proposals := filepath.Join(outDir, "proposals.md")
	if err := os.WriteFile(proposals, []byte(out), 0o644); err != nil {
		return "", usage, err
	}
	return proposals, usage, nil
}

// ReduceRecord is what answered a reduce run, saved as reduce.json beside
// proposals.md: the model and effort each call asked for, and the model the
// harness resolved, for the reduce and, with learn.replay on, its replays,
// and the recall that ran it.
type ReduceRecord struct {
	Model         string `json:"model"`
	Effort        string `json:"effort,omitempty"`
	ModelID       string `json:"model_id,omitempty"`
	ReplayModel   string `json:"replay_model,omitempty"`
	ReplayEffort  string `json:"replay_effort,omitempty"`
	ReplayModelID string `json:"replay_model_id,omitempty"`
	RecallVersion string `json:"recall_version,omitempty"`
}

const reduceFile = "reduce.json"

func (rr ReduceRecord) save(dir string) error {
	data, err := json.MarshalIndent(rr, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, reduceFile), append(data, '\n'), 0o644)
}

// reduceSection is one heading in proposals.md, its stderr warning, and an
// optional line under the heading.
type reduceSection struct{ name, warn, intro string }

// reduceSections are the headings annotate lists held proposals under, in
// the order they print, with the stderr warning for each.
var reduceSections = []reduceSection{
	{name: "Already in review", warn: "%d proposal(s) are already reviewed"},
	{name: "Unsupported proposals", warn: "%d proposal(s) cite no owner-typed evidence"},
	{name: "Name collisions", warn: "proposed skill name(s) already taken: %s"},
	{name: "Scope problems", warn: "%d proposal(s) sit where their evidence says they don't belong"},
	{name: "Off-target proposals", warn: "%d proposal(s) target files outside learn.targets and learn.repos"},
	{name: "Malformed proposals", warn: "%d proposal(s) can't be applied as written",
		intro: "The model wrote these in a form recall can't apply, so they're held back; each line says what's wrong."},
	{name: "Over budget", warn: "%d proposal(s) would put a target over its budget"},
}

// annotate runs the shared gates over the parsed proposals, as the apply
// runs them, and appends one section per heading that holds something. It
// returns, by proposal index, which proposals are held back, so a replay is
// never spent on one that can't go ahead anyway.
func (r *Reducer) annotate(out string, props []Proposal, evidence RunEvidence) (string, []bool) {
	holds, held := r.holdAll(props, evidence)
	for _, sec := range reduceSections {
		var lines, names []string
		for i, h := range holds {
			if held[i] && h.Section == sec.name {
				lines = append(lines, holdLine(props[i], h))
				names = append(names, props[i].Name)
			}
		}
		if len(lines) == 0 {
			continue
		}
		out += "\n## " + sec.name + "\n\n"
		if sec.intro != "" {
			out += sec.intro + "\n\n"
		}
		out += strings.Join(lines, "\n") + "\n"
		if r.Out == nil {
			continue
		}
		if sec.name == "Name collisions" {
			fmt.Fprintf(r.Out, "warning: "+sec.warn+"\n", strings.Join(names, ", "))
		} else {
			fmt.Fprintf(r.Out, "warning: "+sec.warn+"\n", len(lines))
		}
	}
	return out, held
}

// holdLine is a held proposal's line in proposals.md.
func holdLine(p Proposal, h Hold) string {
	switch h.gate {
	case gateReviewed:
		return fmt.Sprintf("- %q: %s; the apply skips it.", p.Title, h.Why)
	case gateUnsupported:
		return fmt.Sprintf("- %q cites no observation the owner typed, only what a tool or model reported; "+
			"the apply holds it back.", p.Title)
	case gateTaken:
		return fmt.Sprintf("- `/%s` is already a skill or command; rename this proposal before applying it.", p.Name)
	case gateNarrow:
		return fmt.Sprintf("- %q %s, and the apply holds it back.", p.Title, h.place)
	case gateOffTarget:
		if p.Target == "" {
			return fmt.Sprintf("- %q names no target; the apply holds it back.", p.Title)
		}
		return fmt.Sprintf("- %q targets %s, which isn't in learn.targets or a learn.repos checkout; move it to a target or drop it.", p.Title, p.Target)
	}
	return fmt.Sprintf("- %q: %s; the apply holds it back.", p.Title, h.Why)
}

// loadedBy names the harnesses that load a global target, when more than
// one harness is enabled, so the reduce can place a lesson only one
// harness's sessions show.
func (r *Reducer) loadedBy(target string) string {
	if len(r.Readers) < 2 {
		return ""
	}
	path := normReader(target, r.Home)
	var names []string
	for name, files := range r.Readers {
		for _, f := range files {
			if normReader(f, r.Home) == path {
				names = append(names, name)
				break
			}
		}
	}
	if len(names) == 0 {
		return " (loaded by no enabled harness)"
	}
	sort.Strings(names)
	return " (loaded by " + strings.Join(names, " and ") + ")"
}
