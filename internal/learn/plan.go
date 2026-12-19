package learn

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/micahhausler/recall/internal/review"
)

// Route is one proposal's place in a plan.
type Route struct {
	Proposal
	// ID is the route's stable id within its plan. Reviews and outcomes are
	// keyed on it, carried through the apply, so nothing downstream depends
	// on the apply model echoing a title exactly.
	ID string
	// Edit are the live files the proposal changes; Script is a graduate's
	// new script.
	Edit   []string
	Script string
	// Enforce is how a graduate's rule is enforced: a script the agent
	// runs, or a hook or permission rule the binary adds to Settings, the
	// live settings file for this route's scope: learn.settings for a
	// global rule, or the repo's own .claude/settings.json for a rule that
	// lives in a repo's context file.
	Enforce  Enforcement
	Settings string
	// Models are the models that answered in the sessions the proposal
	// cites, by the reduce run's evidence record.
	Models []string
	// Skip, when set, is why the binary holds the proposal back from the
	// model.
	Skip string
	// NoCheckout, set with Skip, is the path that held the proposal back
	// because no git checkout holds it.
	NoCheckout string
	// Untracked, set with Skip, is the live file that held the proposal
	// back because its repo doesn't track it.
	Untracked string
}

// Plan is what an apply will do, before any worktree exists.
type Plan struct {
	// Dir is the reduce run's directory, holding proposals.md.
	Dir          string
	Date, Branch string
	Routes       []Route
	// Repos are the live checkouts the routes touch, in first-use order,
	// and Worktrees where each one's worktree goes.
	Repos     []string
	Worktrees []string
}

// route returns the plan's route with that id, or nil.
func (p *Plan) route(id string) *Route {
	if id == "" {
		return nil
	}
	for i := range p.Routes {
		if p.Routes[i].ID == id {
			return &p.Routes[i]
		}
	}
	return nil
}

// Unplaced lists the paths no git checkout holds and the files git doesn't
// track, each once in route order, and how many proposals they hold back.
func (p *Plan) Unplaced() (noCheckout, untracked []string, proposals int) {
	add := func(paths []string, path string) []string {
		if path == "" || slices.Contains(paths, path) {
			return paths
		}
		return append(paths, path)
	}
	for _, r := range p.Routes {
		if r.NoCheckout != "" || r.Untracked != "" {
			proposals++
		}
		noCheckout, untracked = add(noCheckout, r.NoCheckout), add(untracked, r.Untracked)
	}
	return noCheckout, untracked, proposals
}

// allowed reports whether a live file is one the plan's routes may change.
func (p *Plan) allowed() func(live string) bool {
	files := map[string]bool{}
	for _, f := range p.files() {
		files[f] = true
	}
	var skillDirs []string
	for _, r := range p.Routes {
		if r.Skip == "" && r.Kind == "skill" && r.Name != "" && len(r.Edit) == 1 {
			skillDirs = append(skillDirs, filepath.Dir(r.Edit[0]))
		}
	}
	return func(live string) bool {
		if files[live] {
			return true
		}
		for _, dir := range skillDirs {
			if within(live, dir) {
				return true
			}
		}
		return false
	}
}

// files are the live files the plan's routes may change, each once.
func (p *Plan) files() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range p.Routes {
		if r.Skip != "" {
			continue
		}
		for _, path := range append(append([]string{}, r.Edit...), r.Script) {
			if path != "" && !seen[path] {
				seen[path] = true
				out = append(out, path)
			}
		}
	}
	return out
}

// Ready reports how many routes go to the model.
func (p *Plan) Ready() int {
	n := 0
	for _, r := range p.Routes {
		if r.Skip == "" {
			n++
		}
	}
	return n
}

// runDate is the date in a reduce run directory's name, less the suffix a
// day's later runs carry; "" when the name isn't a run's.
func runDate(dir string) string {
	if m := datePattern.FindStringSubmatch(filepath.Base(dir)); m != nil {
		return m[1]
	}
	return ""
}

var (
	datePattern = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:-\d+)?$`)
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	// scriptPattern is a graduated script's whole file name. It ends up in
	// a hook command, so it holds nothing a shell reads as more than a name.
	scriptPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	// plainPath is a path a shell reads as one word with no quoting.
	plainPath = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// Plan reads dir's proposals.md and routes each proposal to the live files
// it changes and the repos that hold them. It creates nothing.
func (a *Applier) Plan(ctx context.Context, dir string) (*Plan, error) {
	if _, err := os.Stat(filepath.Join(dir, "apply.json")); err == nil {
		return nil, fmt.Errorf("%s: %w; delete its apply.json to apply it again", dir, ErrApplied)
	}
	md, err := os.ReadFile(filepath.Join(dir, "proposals.md"))
	if err != nil {
		return nil, err
	}
	evidence, err := LoadRunEvidence(dir)
	if err != nil {
		return nil, err
	}
	replays, err := LoadReplays(dir)
	if err != nil {
		return nil, err
	}
	p := &Plan{Dir: dir, Date: runDate(dir)}
	if p.Date == "" {
		p.Date = a.Clock.Now().Format("2006-01-02")
	}
	p.Branch = "learn-" + p.Date

	props := ParseProposals(string(md))
	// A proposal may start a repo's notes, as the reduce checked it.
	a.addProposedRepoNotes(props, a.norm)

	roots := map[string]string{} // live path -> repo root, "" for none
	rootOf := func(path string) string {
		if r, ok := roots[path]; ok {
			return r
		}
		r, _ := a.Git.RepoRoot(ctx, path)
		roots[path] = r
		return r
	}
	ignoredAt := func(path string) bool {
		return a.Git.IgnoredLive(ctx, path)
	}
	untrackedAt := func(path string) bool {
		return a.Git.UntrackedLive(ctx, path)
	}
	use := func(root string) {
		for _, r := range p.Repos {
			if r == root {
				return
			}
		}
		p.Repos = append(p.Repos, root)
	}

	run := a.newRun(evidence)
	textSize := textBudget()
	for i, prop := range props {
		r := Route{ID: fmt.Sprintf("p-%02d", i+1), Proposal: prop, Models: evidence.models(prop.Candidates)}
		if h, ok := run.before(prop); ok {
			r.Skip = h.Why
		}
		if r.Skip == "" {
			// The reduce run's own replay record: an add whose replay showed
			// the rule changing nothing stays held back.
			r.Skip = replayHold(replays, prop)
		}
		if r.Skip == "" {
			a.route(&r, rootOf, ignoredAt, untrackedAt)
		}
		if r.Skip == "" && a.textMode() {
			if why := textSize(a.textPaths(r)); why != "" {
				r.Skip = why
				r.Edit, r.Script = nil, ""
			}
		}
		// Last, so only an add that is going ahead counts against the ones
		// after it.
		if h, ok := run.budget(prop, r.Skip != ""); ok {
			r.Skip = h.Why
			r.Edit, r.Script = nil, ""
		}
		p.Routes = append(p.Routes, r)
		if r.Skip == "" {
			for _, path := range append(append([]string{}, r.Edit...), r.Script) {
				if path != "" {
					use(rootOf(path))
				}
			}
		}
	}
	return p, a.placeWorktrees(p)
}

// rule returns the ledger rule with that id, or nil.
func (a *Applier) rule(id string) *Rule {
	rules := a.rules()
	for i := range rules {
		if rules[i].ID == id {
			return &rules[i]
		}
	}
	return nil
}

// replaces says why a reword, retire, or graduate can't go ahead, if it
// can't: it must name, with "- replaces:", a rule on the ledger that lives
// in one of the targets it edits.
func (g *Gates) replaces(prop Proposal, targets ...string) string {
	if prop.Replaces == "" {
		return "a " + prop.Kind + " has to name the ledger rule it changes (- replaces:)"
	}
	for _, rule := range g.rules() {
		if rule.ID != prop.Replaces {
			continue
		}
		at := review.Resolve(rule.Target)
		for _, t := range targets {
			if at == t {
				return ""
			}
		}
		return fmt.Sprintf("it replaces %s, which is in %s, not in its target", rule.ID, rule.Target)
	}
	return fmt.Sprintf("it replaces %s, which isn't a rule on the ledger", prop.Replaces)
}

// route sets the live files r changes, or why it can't be applied.
func (a *Applier) route(r *Route, rootOf func(string) string, ignoredAt, untrackedAt func(string) bool) {
	prop := r.Proposal
	switch prop.Kind {
	case "add", "reword", "retire":
		r.Edit = []string{a.norm(prop.Target)}
	case "skill":
		switch {
		case prop.Name != "":
			r.Edit = []string{review.Resolve(filepath.Join(a.Skills, prop.Name, "SKILL.md"))}
		case prop.Target != "":
			// A changed skill is an existing skill file, nothing else: the
			// target is the model's text, and must not reach any other path.
			t := a.norm(prop.Target)
			if st, err := os.Stat(t); filepath.Base(t) != "SKILL.md" || err != nil || !st.Mode().IsRegular() {
				r.Skip = fmt.Sprintf("skill target %q isn't an existing SKILL.md; a new skill needs a name", prop.Target)
				break
			}
			r.Edit = []string{t}
		}
	case "graduate":
		a.routeGraduate(r, rootOf, ignoredAt, untrackedAt)
	}
	if r.Skip == "" {
		need := r.Edit
		if r.Script != "" {
			need = []string{r.Script}
		}
		if r.Enforce.Kind == enforceHook || r.Enforce.Kind == enforcePermission {
			need = append(append([]string{}, need...), r.Settings)
			if r.Script == "" {
				need = need[len(need)-1:]
			}
		}
		for _, path := range need {
			if rootOf(path) == "" {
				r.Skip = fmt.Sprintf("%s isn't in a git checkout, so there's nothing to review it in; review.repos names one whose git directory is elsewhere", path)
				r.NoCheckout = path
				return
			}
		}
		// A live file git doesn't track may be one the owner keeps out of
		// the repo. One that doesn't exist yet is the proposal's to create.
		for _, path := range append(slices.Clone(r.Edit), r.Script) {
			if path != "" && untrackedAt(path) {
				r.Skip = fmt.Sprintf("git doesn't track %s, so the change would commit it as a new file", path)
				r.Untracked = path
				return
			}
		}
	}
}

// routeGraduate sets the live files a graduate changes, or why it can't be applied.
func (a *Applier) routeGraduate(r *Route, rootOf func(string) string, ignoredAt, untrackedAt func(string) bool) {
	prop := r.Proposal
	e, why := parseEnforcement(prop.Enforce, prop.Hook, prop.Permission)
	if why != "" {
		r.Skip = why
		return
	}
	r.Enforce = e
	if e.Kind != enforcePermission {
		name := filepath.Base(strings.Trim(strings.TrimSpace(prop.Target), "`"))
		if prop.Target == "" || !scriptPattern.MatchString(name) {
			r.Skip = fmt.Sprintf("graduate target %q doesn't name a script", prop.Target)
			return
		}
		r.Script = review.Resolve(filepath.Join(a.Bin, name))
	}
	// A graduate turns an existing reviewed rule into enforcement, so it
	// must name that rule, and the rule must live in one of the targets
	// the graduate edits; enforcement that replaces nothing is a new rule
	// that skipped review under another kind. The named rule's own file
	// decides the graduate's scope: a rule in a repo's context file
	// graduates into that repo, a global one into learn.targets.
	if prop.Replaces == "" {
		r.Skip = "a " + prop.Kind + " has to name the ledger rule it changes (- replaces:)"
		return
	}
	rule := a.rule(prop.Replaces)
	if rule == nil {
		r.Skip = fmt.Sprintf("it replaces %s, which isn't a rule on the ledger", prop.Replaces)
		return
	}
	repo := repoOf(a.Repos, review.Resolve(rule.Target))
	if repo != nil && repo.RepoNote {
		r.Skip = fmt.Sprintf("its rule lives in the repo note for %s, and recall changes nothing in that repo, its settings included", repo.Remote)
		return
	}
	if repo == nil {
		gts := make([]string, 0, len(a.Targets))
		for _, t := range a.Targets {
			gts = append(gts, a.norm(t))
		}
		if why := a.replaces(prop, gts...); why != "" {
			r.Skip = why
			return
		}
	}
	settings := ""
	if e.Kind != enforceScript {
		// A repo rule's enforcement goes in that repo's own settings
		// file, so only its sessions carry the hook or permission rule;
		// a global rule's needs learn.settings.
		switch {
		case repo != nil:
			settings = review.Resolve(filepath.Join(repo.Root, filepath.FromSlash(a.Layout.Settings)))
		case a.Settings == "":
			r.Skip = "learn.settings isn't set, so there is no settings file to put a " + e.Kind + " in"
		case ignoredAt(review.Resolve(a.Settings)):
			// Likely a generated file a tool overwrites; an edit there
			// could not be reviewed or would not survive.
			r.Skip = fmt.Sprintf("learn.settings (%s) is a git-ignored file, likely generated; point learn.settings at a tracked layer your generator merges", a.Settings)
		default:
			settings = review.Resolve(a.Settings)
		}
		if r.Skip != "" {
			return
		}
		if data, err := os.ReadFile(settings); err == nil {
			if _, err := parseObject(data); err != nil {
				r.Skip = fmt.Sprintf("%s isn't a JSON object the binary can add to: %v", settings, err)
				return
			}
		}
	}
	// The prose rule it retires: the repo rule's own file, or any of the
	// global targets.
	if repo != nil {
		r.Edit = append(r.Edit, review.Resolve(rule.Target))
	} else {
		for _, t := range a.Targets {
			// An untracked target is left out, unless it holds the rule.
			if t := a.norm(t); rootOf(t) != "" && (t == review.Resolve(rule.Target) || !untrackedAt(t)) {
				r.Edit = append(r.Edit, t)
			}
		}
	}
	if settings != "" {
		r.Edit = append(r.Edit, settings)
		r.Settings = settings
	}
}

// placeWorktrees names a worktree directory per repo under the run.
func (a *Applier) placeWorktrees(p *Plan) error {
	seen := map[string]bool{}
	for _, repo := range p.Repos {
		base := filepath.Base(repo)
		if base == "" || base == "/" || base == "." {
			base = "repo"
		}
		name := base
		for i := 2; seen[name]; i++ {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		seen[name] = true
		p.Worktrees = append(p.Worktrees, filepath.Join(p.Dir, "worktrees", name))
	}
	return nil
}
