package learn

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/version"
)

//go:embed prompts/apply.md
var applyPrompt string

// Applier stages a reduce's proposals as edits in fresh worktrees, one per
// repo they touch, and hands each changed repo to a review publisher.
// Nothing it does writes a live file.
type Applier struct {
	// Gates are the checks and config the apply shares with the reduce: the
	// targets, repos, budget, reviews, and evidence requirements. All paths
	// in them are live, absolute paths.
	Gates
	// Editor makes the edits with file tools confined to the worktrees.
	// When it is nil, Runner answers with no tools, and the binary writes
	// the files its answer returns (apply_text.go).
	Editor model.Editor
	Runner model.Runner
	Model  string
	// Effort is the level the apply model runs at; empty for the harness
	// default.
	Effort    string
	Publisher review.Publisher
	// Check, when set, is a shell command run in each changed worktree with
	// the staged diff on stdin; a nonzero exit holds that repo's change back.
	Check string
	// OwnerInstructions are extensions.learn-apply's text.
	OwnerInstructions string
	Clock             clock.Clock
	Out               io.Writer
}

// Outcome is what happened to one proposal.
type Outcome struct {
	Applied bool   `json:"applied"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	// Route is the plan route the outcome answers, matched by the binary:
	// exactly by kind and title, or by the most alike title of the same
	// kind, since the model may echo a title reworded.
	Route  string   `json:"route,omitempty"`
	Detail string   `json:"detail,omitempty"`
	Paths  []string `json:"paths,omitempty"`
}

// Landed is one repo's change and where it went for review.
type Landed struct {
	Repo      string   `json:"repo"`
	Branch    string   `json:"branch"`
	Base      string   `json:"base"`
	Commit    string   `json:"commit,omitempty"`
	Where     string   `json:"where,omitempty"`
	Proposals []string `json:"proposals"`
	// Routes are the plan route ids behind Proposals, in the same order,
	// and Landed holds, per route id, the rule text an add or reword
	// actually put in this change's staged diff. Commits holds, per route
	// id, the commit that carries the proposal: the change is one commit
	// per proposal, so the owner can drop one before merging.
	Routes  []string          `json:"routes,omitempty"`
	Landed  map[string]string `json:"landed,omitempty"`
	Commits map[string]string `json:"commits,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// ApplyResult is a finished apply, saved as apply.json beside proposals.md.
// Model and Effort are what the apply asked for, and ModelID the model the
// harness resolved.
type ApplyResult struct {
	Date    string `json:"date"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	ModelID string `json:"model_id,omitempty"`
	// RecallVersion is the recall that ran the apply.
	RecallVersion string      `json:"recall_version,omitempty"`
	Changes       []Landed    `json:"changes"`
	Outcomes      []Outcome   `json:"outcomes"`
	Usage         model.Usage `json:"-"`
}

// ErrApplied is a run directory an earlier apply already finished.
var ErrApplied = errors.New("already applied")

// mapping translates live paths into worktree paths.
type mapping struct {
	wts    []*review.Worktree
	public map[*review.Worktree]bool
}

// at returns where live is edited, and in which worktree.
func (m mapping) at(live string) (string, *review.Worktree) {
	var best *review.Worktree
	for _, w := range m.wts {
		if within(live, w.Repo) && (best == nil || len(w.Repo) > len(best.Repo)) {
			best = w
		}
	}
	if best == nil {
		return "", nil
	}
	rel, _ := filepath.Rel(best.Repo, live)
	return filepath.Join(best.Dir, rel), best
}

func within(path, dir string) bool {
	if dir == string(filepath.Separator) {
		return filepath.IsAbs(path)
	}
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

func (a *Applier) mapping(wts []*review.Worktree) mapping {
	m := mapping{wts: wts, public: map[*review.Worktree]bool{}}
	for _, w := range wts {
		for _, pub := range a.Public {
			if within(w.Repo, review.Resolve(pub)) {
				m.public[w] = true
			}
		}
	}
	return m
}

// BuildInput renders the apply model's input for plan, with each repo's
// worktree at wts (in plan.Repos order).
func (a *Applier) BuildInput(plan *Plan, wts []*review.Worktree) string {
	input, _ := a.buildInput(plan, wts)
	return input
}

// buildInput is BuildInput, plus, in text mode, the files the input shows
// and the binary accepts back.
func (a *Applier) buildInput(plan *Plan, wts []*review.Worktree) (string, *textFiles) {
	m := a.mapping(wts)
	var b strings.Builder
	b.WriteString("\n\n# WORKTREES\n\n")
	for _, w := range wts {
		vis := "private"
		if m.public[w] {
			vis = "public"
		}
		fmt.Fprintf(&b, "- %s stands in for %s (%s)\n", w.Dir, w.Repo, vis)
	}

	b.WriteString("\n# TARGETS\n\n")
	listed := false
	all := append([]string{}, a.Targets...)
	for _, repo := range a.Repos {
		for _, f := range repo.Files {
			all = append(all, f.Path)
		}
	}
	for _, t := range all {
		if at, _ := m.at(a.norm(t)); at != "" {
			fmt.Fprintf(&b, "- %s: edit at %s\n", t, at)
			listed = true
		}
	}
	if !listed {
		b.WriteString("(none in a worktree)\n")
	}

	if strings.TrimSpace(a.OwnerInstructions) != "" {
		b.WriteString("\n# OWNER INSTRUCTIONS\n\n")
		b.WriteString(strings.TrimRight(a.OwnerInstructions, "\n") + "\n")
	}

	b.WriteString("\n# PROPOSALS\n")
	for _, r := range plan.Routes {
		if r.Skip != "" {
			continue
		}
		b.WriteString("\n" + r.Text + "\n")
		switch r.Enforce.Kind {
		case enforceHook:
			fmt.Fprintf(&b, "- enforced: the binary adds this script to the harness settings as a %s hook after you finish; "+
				"write the script, remove the prose rule, and leave no pointer to it\n", strings.TrimSpace(r.Enforce.Event+" "+r.Enforce.Matcher))
		case enforcePermission:
			fmt.Fprintf(&b, "- enforced: the binary adds the permission rule \"%s %s\" to the harness settings after you finish; "+
				"only remove the prose rule, and report the target file you changed\n", r.Enforce.Verb, r.Enforce.Rule)
			continue
		}
		if r.Script != "" {
			at, _ := m.at(r.Script)
			fmt.Fprintf(&b, "- script: %s\n", at)
			continue
		}
		for _, e := range r.Edit {
			at, _ := m.at(e)
			fmt.Fprintf(&b, "- edit: %s\n", at)
		}
	}

	// The text of each rule an add displaces, so the model removes the
	// right bullet.
	var displaced []string
	for _, r := range plan.Routes {
		if r.Skip != "" || r.Displaces == "" {
			continue
		}
		for _, rule := range a.rules() {
			if rule.ID == r.Displaces {
				displaced = append(displaced, fmt.Sprintf("Rule[%s]: %s", rule.ID, rule.Text))
			}
		}
	}
	if len(displaced) > 0 {
		b.WriteString("\n# DISPLACED RULES\n\n" + strings.Join(displaced, "\n") + "\n")
	}
	if !a.textMode() {
		return applyPrompt + b.String(), nil
	}
	tf := a.textFiles(plan, m)
	tf.pickMarker(b.String())
	tf.render(&b)
	return strings.ReplaceAll(applyTextPrompt, defaultMarker, tf.marker) + b.String(), tf
}

// PlannedWorktrees are the worktrees plan would create, for a dry run's
// input; nothing exists at their paths yet.
func PlannedWorktrees(plan *Plan) []*review.Worktree {
	wts := make([]*review.Worktree, len(plan.Repos))
	for i, repo := range plan.Repos {
		wts[i] = &review.Worktree{Repo: repo, Dir: plan.Worktrees[i], Branch: plan.Branch}
	}
	return wts
}

var outcomeLine = regexp.MustCompile(`^(Applied|Skipped)\[([a-z]+)\]:\s*(.+)$`)

// ParseOutcomes reads the apply model's summary lines. Anything else in
// its output is ignored.
func ParseOutcomes(out string) []Outcome {
	var outcomes []Outcome
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		mt := outcomeLine.FindStringSubmatch(line)
		if mt == nil {
			continue
		}
		o := Outcome{Applied: mt[1] == "Applied", Kind: mt[2], Title: mt[3]}
		if o.Applied {
			// Paths never hold " -- "; a title might.
			if i := strings.LastIndex(mt[3], " -- "); i >= 0 {
				o.Title = mt[3][:i]
				rest := mt[3][i+4:]
				// A note after the paths, despite the prompt, isn't a path.
				if j := strings.Index(rest, " ("); j >= 0 {
					o.Detail = strings.TrimSuffix(strings.TrimSpace(rest[j+2:]), ")")
					rest = rest[:j]
				}
				for _, p := range strings.Split(rest, ",") {
					if p = strings.Trim(strings.TrimSpace(p), "`"); p != "" {
						o.Paths = append(o.Paths, p)
					}
				}
			}
		} else if title, why, ok := strings.Cut(mt[3], " -- "); ok {
			o.Title, o.Detail = title, strings.TrimSpace(why)
		}
		o.Title = strings.TrimSpace(o.Title)
		outcomes = append(outcomes, o)
	}
	return outcomes
}

// titleSimilarity is how alike a model outcome's title and a route's title
// must be, by their words, to be the same proposal when nothing matches
// exactly.
const titleSimilarity = 0.5

// matchOutcomes links the model's outcome lines back to the plan's routes:
// first by kind and title exactly, then by the most alike title of the same
// kind, best pair first. The model may echo a reworded title, and nothing
// downstream should hang on the echo.
func matchOutcomes(routes []Route, outcomes []Outcome) {
	taken := map[string]bool{}
	open := func(r *Route) bool { return r.Skip == "" && !taken[r.ID] }
	for i := range outcomes {
		o := &outcomes[i]
		for j := range routes {
			if r := &routes[j]; open(r) && r.Kind == o.Kind && r.Title == o.Title {
				o.Route = r.ID
				taken[r.ID] = true
				break
			}
		}
	}
	type pair struct {
		oi, rj int
		sim    float64
	}
	var pairs []pair
	for i := range outcomes {
		if outcomes[i].Route != "" {
			continue
		}
		for j := range routes {
			if r := &routes[j]; open(r) && r.Kind == outcomes[i].Kind {
				if sim := similarity(outcomes[i].Title, r.Title); sim >= titleSimilarity {
					pairs = append(pairs, pair{i, j, sim})
				}
			}
		}
	}
	sort.SliceStable(pairs, func(a, b int) bool { return pairs[a].sim > pairs[b].sim })
	for _, p := range pairs {
		if o := &outcomes[p.oi]; o.Route == "" && open(&routes[p.rj]) {
			o.Route = routes[p.rj].ID
			taken[routes[p.rj].ID] = true
		}
	}
}

// stagedSettings is one live settings file as staged in its worktree.
type stagedSettings struct {
	at string
	wt *review.Worktree
}

// settingsSession owns the staged settings files for one apply run and
// holds the run's invariant in one place: nothing a model writes to a
// settings file survives. Each hook or permission route names its own live
// settings file: learn.settings for a global rule, a repo's
// .claude/settings.json for a repo's. Every one of them, plus
// learn.settings whenever it is staged, is the binary's to edit, and is put
// back before the binary makes its own edits: preflight resets after its
// trial edits, and reapply resets before adding the applied routes' edits.
type settingsSession struct {
	a     *Applier
	m     mapping
	files map[string]stagedSettings
}

// stageSettings collects the staged settings files that learn.settings and
// the plan's routes name.
func (a *Applier) stageSettings(plan *Plan, m mapping) *settingsSession {
	s := &settingsSession{a: a, m: m, files: map[string]stagedSettings{}}
	if a.Settings != "" {
		if at, wt := m.at(review.Resolve(a.Settings)); wt != nil {
			s.files[review.Resolve(a.Settings)] = stagedSettings{at, wt}
		}
	}
	for _, r := range plan.Routes {
		if r.Skip == "" && r.Settings != "" {
			if at, wt := m.at(r.Settings); wt != nil {
				s.files[r.Settings] = stagedSettings{at, wt}
			}
		}
	}
	return s
}

// at is the staged path of the route's settings file.
func (s *settingsSession) at(r *Route) (string, error) {
	f, ok := s.files[r.Settings]
	if !ok {
		return "", errors.New("the settings file isn't in what was staged")
	}
	// The worktree comes from the remote: no symlink out of it, and none on
	// the way to the file, which git stages by the path the route names.
	if err := confinedWrite(f.at, f.wt.Dir); err != nil {
		return "", err
	}
	if err := noSymlinkBetween(f.wt.Dir, f.at); err != nil {
		return "", err
	}
	return f.at, nil
}

// reset puts every staged settings file back to its committed state.
func (s *settingsSession) reset(ctx context.Context) error {
	for _, f := range s.files {
		rel, err := filepath.Rel(f.wt.Dir, f.at)
		if err != nil {
			return err
		}
		if err := f.wt.Restore(ctx, rel); err != nil {
			return err
		}
	}
	return nil
}

// preflight tries each hook or permission edit on its staged settings file
// before the model runs, then resets. One the binary can't make is held
// back now, while nothing has removed the prose rule it would have
// replaced.
func (s *settingsSession) preflight(ctx context.Context, plan *Plan, res *ApplyResult) error {
	for i := range plan.Routes {
		r := &plan.Routes[i]
		if r.Skip != "" || (r.Enforce.Kind != enforceHook && r.Enforce.Kind != enforcePermission) {
			continue
		}
		at, err := s.at(r)
		if err == nil {
			err = Enforce(at, r.Enforce, s.a.hookCommand(r.Script))
		}
		if err != nil {
			r.Skip = "the binary can't add it to the settings file: " + err.Error()
			res.Outcomes = append(res.Outcomes, Outcome{Kind: r.Kind, Title: r.Title, Route: r.ID, Detail: r.Skip})
		}
	}
	return s.reset(ctx)
}

// reapply runs after the model. The settings files are the binary's to
// edit, and only in the shapes Enforce writes: whatever the model did to
// them is undone, then each applied proposal's hook or permission rule is
// added. A graduated hook whose script trips the tripwire, and a skill
// whose frontmatter newly grants tools, is held back first, with every
// proposal that shares a file with it, so its edits go back as the
// change is staged.
func (s *settingsSession) reapply(ctx context.Context, plan *Plan, res *ApplyResult) error {
	if err := s.reset(ctx); err != nil {
		return err
	}
	if err := s.a.holdUnsafe(ctx, plan, res, s.m); err != nil {
		return err
	}
	for _, r := range plan.Routes {
		if r.Skip != "" || (r.Enforce.Kind != enforceHook && r.Enforce.Kind != enforcePermission) {
			continue
		}
		for i := range res.Outcomes {
			o := &res.Outcomes[i]
			if !o.Applied || o.Route != r.ID {
				continue
			}
			at, err := s.at(&r)
			if err == nil {
				err = Enforce(at, r.Enforce, s.a.hookCommand(r.Script))
			}
			if err != nil {
				// The model has already removed the prose rule, so publishing
				// would retire a rule with nothing enforcing it. Stop the run.
				return fmt.Errorf("graduate %q: %w; nothing was published", r.Title, err)
			}
			o.Paths = append(o.Paths, at)
		}
	}
	return nil
}

// holdUnsafe holds back each applied graduate whose hook script trips the
// tripwire and each applied skill whose frontmatter newly grants tools,
// with the reason, and every unskipped proposal that shares a file with a
// held one, then puts the held proposals' files back as they were.
func (a *Applier) holdUnsafe(ctx context.Context, plan *Plan, res *ApplyResult, m mapping) error {
	applied := map[string]bool{}
	for _, o := range res.Outcomes {
		if o.Applied {
			applied[o.Route] = true
		}
	}
	held := map[string]string{}
	for _, r := range plan.Routes {
		if r.Skip != "" || !applied[r.ID] {
			continue
		}
		var err error
		if r.Script != "" && r.Enforce.Kind == enforceHook {
			err = a.hookScriptOK(m, r.Script)
		}
		if err == nil {
			err = skillGrantsOK(ctx, m, r)
		}
		if err != nil {
			held[r.ID] = err.Error()
		}
	}
	for grew := len(held) > 0; grew; {
		grew = false
		for _, r := range plan.Routes {
			if r.Skip != "" || held[r.ID] != "" {
				continue
			}
			for id := range held {
				if o := plan.route(id); o != nil && a.sharesFile(r, *o) {
					held[r.ID] = fmt.Sprintf("it shares a file with %s %q, which was held back", o.Kind, o.Title)
					grew = true
					break
				}
			}
		}
	}
	for i := range plan.Routes {
		r := &plan.Routes[i]
		why, ok := held[r.ID]
		if !ok {
			continue
		}
		r.Skip = why
		found := false
		for j := range res.Outcomes {
			if o := &res.Outcomes[j]; o.Route == r.ID {
				o.Applied, o.Detail, found = false, why, true
			}
		}
		if !found {
			res.Outcomes = append(res.Outcomes, Outcome{Kind: r.Kind, Title: r.Title, Route: r.ID, Detail: why})
		}
		for _, live := range a.ownFiles(*r) {
			if err := restoreLive(ctx, m, live); err != nil {
				return fmt.Errorf("holding back %s %q: %w", r.Kind, r.Title, err)
			}
		}
	}
	return nil
}

// restoreLive puts one live file's staged copy back, and with a skill
// directory, every file the stage changed in it.
func restoreLive(ctx context.Context, m mapping, live string) error {
	at, w := m.at(live)
	if w == nil {
		return nil
	}
	rel, err := filepath.Rel(w.Dir, at)
	if err != nil {
		return err
	}
	changed, err := w.Changed(ctx)
	if err != nil {
		return err
	}
	for _, c := range changed {
		if c == filepath.ToSlash(rel) || within(filepath.Join(w.Dir, c), at) {
			if err := w.Restore(ctx, c); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownFiles are the live files a route changes, settings files aside,
// which the binary resets: a graduate's script and the file of the rule
// it retires, a skill's directory, or what else it edits.
func (a *Applier) ownFiles(r Route) []string {
	var out []string
	switch {
	case r.Kind == "graduate":
		out = append(out, r.Script)
		if rule := a.rule(r.Proposal.Replaces); rule != nil {
			out = append(out, review.Resolve(rule.Target))
		}
	case r.Kind == "skill" && r.Name != "" && len(r.Edit) == 1:
		out = append(out, filepath.Dir(r.Edit[0]))
	default:
		out = slices.DeleteFunc(slices.Clone(r.Edit), func(s string) bool { return s == r.Settings })
	}
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

// sharesFile reports two routes that change one file.
func (a *Applier) sharesFile(x, y Route) bool {
	for _, p := range a.ownFiles(x) {
		for _, q := range a.ownFiles(y) {
			if within(p, q) || within(q, p) {
				return true
			}
		}
	}
	return false
}

// Run applies plan: a worktree per repo, one model run with file tools
// confined to them (or, in text mode, with none, the binary writing its
// answer), then a commit and a publish per repo that changed.
// It writes apply-input.md, apply.md (the model's output), and apply.json
// (the result) into the plan's directory.
func (a *Applier) Run(ctx context.Context, plan *Plan) (*ApplyResult, error) {
	res := &ApplyResult{Date: plan.Date, Model: a.Model, Effort: a.Effort, RecallVersion: version.Version, Changes: []Landed{}}
	for _, r := range plan.Routes {
		if r.Skip != "" {
			res.Outcomes = append(res.Outcomes, Outcome{Kind: r.Kind, Title: r.Title, Route: r.ID, Detail: r.Skip})
		}
	}
	if plan.Ready() == 0 {
		return res, a.save(plan, res)
	}

	var wts []*review.Worktree
	cleanup := func() {
		// Still runs when ctx is what ended the run.
		ctx := context.WithoutCancel(ctx)
		for _, w := range wts {
			_ = w.Remove(ctx, false)
		}
	}
	done := false
	defer func() {
		if !done {
			cleanup()
		}
	}()
	var unstarted []string
	var causes []error
	for i, repo := range plan.Repos {
		w, err := a.Git.AddWorktree(ctx, repo, plan.Worktrees[i], plan.Branch)
		if err == nil {
			// A publisher that opens the change as someone else, like a bot,
			// says so before the first commit, so the commits are theirs too.
			if c, ok := a.Publisher.(review.Committer); ok {
				if w.AuthorName, w.AuthorEmail, err = c.Committer(ctx, w); err != nil {
					// Still runs when ctx is what ended the call.
					err = errors.Join(fmt.Errorf("%s: %w", repo, err), w.Remove(context.WithoutCancel(ctx), false))
				}
			}
		}
		if err != nil {
			unstarted, causes = append(unstarted, repo), append(causes, err)
			continue
		}
		wts = append(wts, w)
	}
	if len(unstarted) > 0 && len(wts) == 0 {
		return nil, causes[0]
	}
	// One repo that can't start a branch holds back its own proposals; the
	// rest go on.
	for i, repo := range unstarted {
		a.holdRepo(ctx, plan, res, repo, causes[i])
	}

	// What a git hook wrote as each worktree was added.
	before := map[*review.Worktree]map[string]string{}
	for _, w := range wts {
		before[w] = stamps(ctx, w)
	}
	m := a.mapping(wts)
	settings := a.stageSettings(plan, m)
	if err := settings.preflight(ctx, plan, res); err != nil {
		return nil, err
	}
	if plan.Ready() == 0 {
		cleanup()
		done = true
		_ = os.Remove(filepath.Join(plan.Dir, "worktrees"))
		return res, errors.Join(a.save(plan, res), unstartedErr(unstarted))
	}

	var modelOutcomes []Outcome
	var err error
	if a.textMode() {
		modelOutcomes, err = a.runText(ctx, plan, wts, res)
	} else {
		modelOutcomes, err = a.runEditor(ctx, plan, wts, res)
	}
	if err != nil {
		return nil, err
	}
	matchOutcomes(plan.Routes, modelOutcomes)
	reported := map[string]bool{}
	for _, o := range modelOutcomes {
		reported[o.Route] = true
	}
	res.Outcomes = append(res.Outcomes, modelOutcomes...)
	for _, r := range plan.Routes {
		if r.Skip == "" && !reported[r.ID] {
			res.Outcomes = append(res.Outcomes, Outcome{Kind: r.Kind, Title: r.Title, Route: r.ID,
				Detail: "the apply model reported nothing for it; check the diff"})
		}
	}

	if err := settings.reapply(ctx, plan, res); err != nil {
		return nil, err
	}

	// An applied proposal that names a rule to displace must really remove
	// it: the owner reviews the trade as one diff, and the ledger records
	// the displaced rule as retired by this review. If the displaced text
	// is still a bullet in the staged file, the trade didn't happen, so the
	// run stops with nothing published.
	appliedRoutes := map[string]bool{}
	for _, o := range res.Outcomes {
		if o.Applied {
			appliedRoutes[o.Route] = true
		}
	}
	for _, r := range plan.Routes {
		if r.Skip != "" || r.Displaces == "" || !appliedRoutes[r.ID] {
			continue
		}
		for _, rule := range a.rules() {
			if rule.ID != r.Displaces {
				continue
			}
			at, _ := m.at(review.Resolve(rule.Target))
			if at == "" {
				continue
			}
			if data, err := os.ReadFile(at); err == nil && hasBullet(data, rule.Text) {
				return nil, fmt.Errorf("%s %q: the rule it displaces (%s: %q) is still in %s; nothing was published",
					r.Kind, r.Title, rule.ID, rule.Text, rule.Target)
			}
		}
	}

	done = true // a failed check keeps its worktree staged
	// Nothing is committed yet: a run its context ends here keeps nothing.
	kept := func(w *review.Worktree, err error) error {
		if ctx.Err() != nil {
			cleanup()
			return fmt.Errorf("%s: %w", w.Dir, err)
		}
		return fmt.Errorf("%s: %w (worktree kept)", w.Dir, err)
	}
	var changed []*review.Worktree
	paths, routed := map[*review.Worktree][]string{}, map[*review.Worktree][]string{}
	stuck := map[*review.Worktree]error{} // why a repo's change is held back
	for _, w := range wts {
		p, err := w.Changed(ctx)
		if err != nil {
			return nil, kept(w, err)
		}
		// What a git hook wrote when the worktree was added stays as it is,
		// neither put back nor committed.
		p = slices.DeleteFunc(p, func(rel string) bool { return untouched(before[w], w.Dir, rel) })
		// Only a routed path is ever committed. Any other file goes back as
		// it was, so nothing run in the worktree from here on, learn.check or
		// a git hook, reads what the model left in it.
		r, _ := a.routed(plan, m, w, p)
		var other []string
		for _, rel := range p {
			if !slices.Contains(r, rel) {
				if err := w.Restore(ctx, rel); err != nil {
					err = fmt.Errorf("putting back %s: %w", rel, err)
					if ctx.Err() != nil {
						return nil, kept(w, err)
					}
					// This repo's change stays staged; the others go on.
					stuck[w] = err
					break
				}
				other = append(other, rel)
			}
		}
		if len(other) > 0 {
			fmt.Fprintf(a.out(), "recall: apply: %s: put back files no proposal was routed to: %s\n", w.Repo, strings.Join(other, ", "))
		}
		if len(r) == 0 {
			if err := w.Remove(ctx, false); err != nil {
				fmt.Fprintf(a.out(), "recall: %v\n", err)
			}
			continue
		}
		changed = append(changed, w)
		paths[w], routed[w] = r, r
	}

	// A linked proposal the model reported applied changed a routed file
	// somewhere.
	placed := place(plan, res.Outcomes, m, changed, routed)
	for i := range res.Outcomes {
		if o := &res.Outcomes[i]; o.Applied && o.Route != "" && len(placed[i]) == 0 {
			o.Applied, o.Detail = false, "the apply model reported it applied, but none of its files changed"
		}
	}

	var failed []string
	for _, w := range changed {
		var l Landed
		if err := stuck[w]; err != nil {
			l = Landed{Repo: w.Repo, Branch: w.Branch, Base: w.Base, Proposals: []string{},
				Error: fmt.Sprintf("%v; the change is staged in %s", err, w.Dir)}
		} else {
			l = a.land(ctx, plan, res, m, w, paths[w], placed)
		}
		if l.Error != "" {
			failed = append(failed, w.Repo)
		}
		res.Changes = append(res.Changes, l)
	}
	_ = os.Remove(filepath.Join(plan.Dir, "worktrees")) // only when empty
	if err := a.save(plan, res); err != nil {
		return res, err
	}
	if len(failed) > 0 {
		return res, errors.Join(fmt.Errorf("change not published for %s; see apply.json", strings.Join(failed, ", ")), unstartedErr(unstarted))
	}
	return res, unstartedErr(unstarted)
}

// holdRepo holds back every proposal that changes a file in repo, which
// has no worktree to change it in.
func (a *Applier) holdRepo(ctx context.Context, plan *Plan, res *ApplyResult, repo string, cause error) {
	for i := range plan.Routes {
		r := &plan.Routes[i]
		if r.Skip != "" {
			continue
		}
		for _, path := range append(append(append([]string(nil), r.Edit...), r.Script), r.Settings) {
			if path == "" {
				continue
			}
			if root, _ := a.Git.RepoRoot(ctx, path); root == repo {
				r.Skip = fmt.Sprintf("no review branch could be started: %v", cause)
				res.Outcomes = append(res.Outcomes, Outcome{Kind: r.Kind, Title: r.Title, Route: r.ID, Detail: r.Skip})
				break
			}
		}
	}
}

// unstartedErr names the repos whose proposals were held back for want of
// a worktree, or is nil.
func unstartedErr(repos []string) error {
	if len(repos) == 0 {
		return nil
	}
	return fmt.Errorf("no review branch could be started in %s; see apply.json", strings.Join(repos, ", "))
}

// runEditor runs the Editor with file tools confined to the worktrees, and
// returns the outcomes it reports.
func (a *Applier) runEditor(ctx context.Context, plan *Plan, wts []*review.Worktree, res *ApplyResult) ([]Outcome, error) {
	if a.Editor == nil {
		return nil, errors.New("apply: no editor or runner to apply with")
	}
	input := a.BuildInput(plan, wts)
	dirs := make([]string, len(wts))
	for i, w := range wts {
		dirs[i] = w.Dir
	}
	// The harness won't let the model edit under a .claude directory, so it
	// edits copies (shadow.go).
	input, shadowRoot, shadows, err := shadowClaudeDirs(input, plan.Dir, dirs)
	if err != nil {
		return nil, err
	}
	if shadowRoot != "" {
		dirs = append(dirs, shadowRoot)
		defer os.RemoveAll(shadowRoot)
	}
	if err := os.WriteFile(filepath.Join(plan.Dir, "apply-input.md"), []byte(input), 0o644); err != nil {
		return nil, err
	}
	out, usage, err := a.Editor.Edit(ctx, a.call(), input, dirs)
	res.Usage, res.ModelID = usage, usage.ModelID
	if err != nil {
		return nil, fmt.Errorf("apply model: %w", err)
	}
	if err := syncBack(shadows); err != nil {
		return nil, err
	}
	out = unshadow(out, shadows)
	if err := os.WriteFile(filepath.Join(plan.Dir, "apply.md"), []byte(out), 0o644); err != nil {
		return nil, err
	}
	return ParseOutcomes(out), nil
}

// runText runs the Runner with no tools, writes the files its answer
// returns, and returns the outcomes it reports.
func (a *Applier) runText(ctx context.Context, plan *Plan, wts []*review.Worktree, res *ApplyResult) ([]Outcome, error) {
	input, tf := a.buildInput(plan, wts)
	if err := os.WriteFile(filepath.Join(plan.Dir, "apply-input.md"), []byte(input), 0o644); err != nil {
		return nil, err
	}
	out, usage, err := a.Runner.Run(ctx, a.call(), input)
	res.Usage, res.ModelID = usage, usage.ModelID
	if err != nil {
		return nil, fmt.Errorf("apply model: %w", err)
	}
	if err := os.WriteFile(filepath.Join(plan.Dir, "apply.md"), []byte(out), 0o644); err != nil {
		return nil, err
	}
	outcomes, err := a.writeAnswer(out, tf)
	if err != nil {
		return nil, fmt.Errorf("apply model: %w", err)
	}
	return outcomes, nil
}

func (a *Applier) save(plan *Plan, res *ApplyResult) error {
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(plan.Dir, "apply.json"), append(data, '\n'), 0o644)
}

func (a *Applier) out() io.Writer {
	if a.Out != nil {
		return a.Out
	}
	return io.Discard
}

// call is the model and effort the apply runs.
func (a *Applier) call() model.Call { return model.Call{Model: a.Model, Effort: a.Effort} }
