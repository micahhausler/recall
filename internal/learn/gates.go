package learn

import (
	"fmt"
	"strings"

	"github.com/micahhausler/recall/internal/review"
)

// Gates are the checks the reduce and the apply share, and the config they
// read. Both steps run them through one gateRun, in one order; the apply
// adds checks of its own that need git and the filesystem.
type Gates struct {
	// Targets are the global context files rules may live in
	// (learn.targets), and Repos the checkouts whose own context files a
	// repo-only lesson may land in (learn.repos). Home expands a ~ in a
	// proposal's target to compare against them.
	Targets []string
	Repos   []Repo
	Home    string
	// Git say where the checkouts with a separate git directory keep it
	// (review.repos).
	Git review.GitDirs
	// Layout is where the harnesses look inside a repo.
	Layout RepoLayout
	// Repo notes is the directory of the owner's files of rules for repos
	// recall doesn't change (learn.repo_notes); empty offers none. Repos
	// holds the repo notes that exist, and the reduce and apply add the ones
	// a run needs.
	RepoNotes string
	// NoteHarnesses are the enabled harnesses that load repo notes; a
	// lesson only other harnesses showed can't go in one.
	NoteHarnesses []string
	// Skills and Bin are where a new skill and a graduated script go
	// (learn.skills, learn.bin). Settings is the harness settings file a
	// graduated hook or permission rule goes in (learn.settings); empty
	// leaves those unoffered.
	Skills, Bin, Settings string
	// Taken are the skill and slash command names that already exist; a
	// proposed new skill must not reuse one.
	Taken []string
	// Public lists live paths shared publicly (keep.public); a repo note
	// under one is held back.
	Public []string
	// Budget is how many tokens a target may cost (learn.budget); 0 is no
	// budget.
	Budget int
	// Ledger is the one source of the rules the budget and scope checks
	// read, and of the reviews — earlier proposals and the owner's verdicts
	// — that hold a matching proposal back. Nil means no rules and no
	// reviews.
	Ledger *Ledger
	// RequireOwnerEvidence holds back a new rule or skill that cites no
	// observation the owner typed; always on outside tests.
	// RepeatEvidenceSessions, when above 0, lets an add rest on repeat
	// evidence alone when the repeat was counted in at least that many
	// sessions (learn.repeat_evidence_sessions).
	RequireOwnerEvidence   bool
	RepeatEvidenceSessions int
	// Readers maps each enabled harness to every file it loads: its
	// context files and what they pull in, by lint's resolution. Own maps
	// a harness to the context file its own lessons go in. With fewer than
	// two harnesses, harness scope checks nothing.
	Readers map[string][]string
	Own     map[string]string
}

// rules are the ledger's rules, which the budget and scope checks read.
func (g *Gates) rules() []Rule {
	if g.Ledger == nil {
		return nil
	}
	return g.Ledger.Rules
}

// reviews are the ledger's reviews: earlier proposals and the owner's
// verdicts.
func (g *Gates) reviews() []Review {
	if g.Ledger == nil {
		return nil
	}
	return g.Ledger.Reviews
}

// reviewed says why p is held back for an earlier review, if it is: the
// same proposal still waits for the owner, or the same text was rejected.
func (g *Gates) reviewed(p Proposal) string {
	h := ruleHash(p.Rule)
	for _, rv := range g.reviews() {
		switch rv.Verdict {
		case review.Pending:
			if (rv.Kind == p.Kind && rv.Title == p.Title) || (h != "" && rv.RuleHash == h) {
				return "already waiting for review in " + rv.Place()
			}
		case review.Closed:
			if h != "" && rv.RuleHash == h {
				return fmt.Sprintf("the same text was rejected in %s on %s", rv.Place(), rv.Decided)
			}
		}
	}
	return ""
}

// scopeProblem says why a proposal can't go to its repo-scoped place, if it
// can't, by the reduce run's evidence record.
func (g *Gates) scopeProblem(p Proposal, target string, e RunEvidence) string {
	if why := scopeProblem(p, target, g.Repos, e, g.Home, g.rules()); why != "" {
		return why
	}
	repo, _ := scopeRepo(p, target, g.Repos, g.rules())
	return repoNoteHarnessProblem(p, repo, e, g.NoteHarnesses)
}

// narrowScope names the one listed repo all of a global add's evidence
// comes from, if there is one: the rule belongs in that repo's own context
// file.
func (g *Gates) narrowScope(p Proposal, target string, e RunEvidence) *Repo {
	return narrowScope(p, target, g.Repos, e, g.Home)
}

// harnessScope says why an add can't go to its target by harness scope,
// if it can't.
func (g *Gates) harnessScope(p Proposal, target string, e RunEvidence) string {
	return harnessScope(p, target, g.Repos, e, g.Readers, g.Own, g.Home)
}

// unsupported reports whether the gates hold p back for citing no
// observation the owner typed.
func (g *Gates) unsupported(p Proposal, e RunEvidence) bool {
	return g.RequireOwnerEvidence && needsOwnerEvidence(p) && !supported(p, e, g.RepeatEvidenceSessions)
}

// norm is a proposal's or config's target as a path to compare.
func (g *Gates) norm(p string) string {
	return normReader(p, g.Home)
}

// The gates, in the order they hold a proposal back.
const (
	gateReviewed = iota + 1
	gateUnsupported
	gateScope
	gatePublic
	gateNarrow
	gateHarness
	gateOffTarget
	gateMalformed
	gateTaken
	gateBudget
)

// Hold is why the shared gates hold a proposal back.
type Hold struct {
	Section string // the proposals.md heading it is listed under
	Why     string // Route.Skip text
	gate    int
	place   string // narrow scope: narrowPlace filled in
}

// narrowPlace is the narrow-scope hold's text after "it ".
const narrowPlace = "targets a global file, and every session behind it ran in %s; it belongs in %s"

// gateRun checks one run's proposals in order.
type gateRun struct {
	g        *Gates
	evidence RunEvidence
	targets  map[string]bool
	taken    map[string]bool
	budgeter *budgeter
}

// newRun starts one run's checks; build it after the run's repo notes are
// added.
func (g *Gates) newRun(e RunEvidence) *gateRun {
	r := &gateRun{g: g, evidence: e, targets: map[string]bool{}, taken: map[string]bool{},
		budgeter: newBudgeter(g.Budget, g.rules())}
	for _, t := range g.Targets {
		r.targets[g.norm(t)] = true
	}
	for _, repo := range g.Repos {
		for _, f := range repo.Files {
			r.targets[g.norm(f.Path)] = true
		}
	}
	for _, t := range g.Taken {
		r.taken[strings.ToLower(t)] = true
	}
	return r
}

// before is the first gate that holds p, budget aside, in the one order
// both steps use.
func (r *gateRun) before(p Proposal) (Hold, bool) {
	g, e, target := r.g, r.evidence, r.g.norm(p.Target)
	hold := func(gate int, section, why string) (Hold, bool) {
		return Hold{Section: section, Why: why, gate: gate}, true
	}
	if why := g.reviewed(p); why != "" {
		return hold(gateReviewed, "Already in review", why)
	}
	if g.unsupported(p, e) {
		return hold(gateUnsupported, "Unsupported proposals", "none of its evidence is an observation the owner typed")
	}
	if why := g.scopeProblem(p, target, e); why != "" {
		return hold(gateScope, "Scope problems", why)
	}
	if repoNoteRemote(g.RepoNotes, target) != "" {
		if why := publicNote(target, g.Public, review.Resolve); why != "" {
			return hold(gatePublic, "Scope problems", why)
		}
	}
	if repo := g.narrowScope(p, target, e); repo != nil {
		place := fmt.Sprintf(narrowPlace, repo.Name(g.Home), repo.home())
		return Hold{Section: "Scope problems", Why: "it " + place, gate: gateNarrow, place: place}, true
	}
	if why := g.harnessScope(p, target, e); why != "" {
		return hold(gateHarness, "Scope problems", why)
	}
	const malformed = "Malformed proposals"
	switch p.Kind {
	case "add", "reword", "retire":
		if p.Target == "" || !r.targets[target] {
			return hold(gateOffTarget, "Off-target proposals", fmt.Sprintf("target %q isn't in learn.targets", p.Target))
		}
		// A reword or retire must name the reviewed rule it changes.
		if p.Kind != "add" {
			if why := g.replaces(p, target); why != "" {
				return hold(gateMalformed, malformed, why)
			}
		}
	case "skill":
		switch {
		case p.Name != "" && !namePattern.MatchString(p.Name):
			return hold(gateMalformed, malformed, fmt.Sprintf("skill name %q isn't lowercase-with-hyphens", p.Name))
		case p.Name != "" && r.taken[strings.ToLower(p.Name)]:
			return hold(gateTaken, "Name collisions", fmt.Sprintf("/%s is already a skill or command", p.Name))
		case p.Name == "" && p.Target == "":
			return hold(gateMalformed, malformed, "a skill proposal names neither a new skill nor the skill it changes")
		}
	case "graduate":
	default:
		return hold(gateMalformed, malformed, fmt.Sprintf("unknown kind %q", p.Kind))
	}
	return Hold{}, false
}

// budget runs last, in proposal order; held says something already holds p,
// so it takes no room.
func (r *gateRun) budget(p Proposal, held bool) (Hold, bool) {
	if held {
		return Hold{}, false
	}
	if why := r.budgeter.check(p, r.g.norm(p.Target)); why != "" {
		return Hold{Section: "Over budget", Why: why, gate: gateBudget}, true
	}
	return Hold{}, false
}

// holdAll runs every shared gate over a run's proposals, as the reduce does,
// and returns each one's hold by index.
func (g *Gates) holdAll(props []Proposal, e RunEvidence) ([]Hold, []bool) {
	run := g.newRun(e)
	holds := make([]Hold, len(props))
	held := make([]bool, len(props))
	for i, p := range props {
		holds[i], held[i] = run.before(p)
		if h, ok := run.budget(p, held[i]); ok {
			holds[i], held[i] = h, true
		}
	}
	return holds, held
}
