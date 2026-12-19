package learn

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/micahhausler/recall/internal/review"
)

// land commits one worktree's change and publishes it. A failed check
// leaves the worktree staged for a look; a failed publish keeps the
// committed branch.
func (a *Applier) land(ctx context.Context, plan *Plan, res *ApplyResult, m mapping, w *review.Worktree,
	changed []string, placed []map[*review.Worktree][]string) Landed {
	l := Landed{Repo: w.Repo, Branch: w.Branch, Base: w.Base, Proposals: []string{}}

	// The model's writes never set modes, and a graduated script must run.
	if bin, bw := m.at(review.Resolve(a.Bin)); bw == w {
		for _, rel := range changed {
			path := filepath.Join(w.Dir, rel)
			if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && within(path, bin) {
				if err := os.Chmod(path, 0o755); err != nil {
					l.Error = fmt.Sprintf("making %s executable: %v", rel, err)
					return l
				}
			}
		}
	}

	var lines []string
	var applied []Outcome
	relsOf := map[string][]string{} // route id -> the changed paths it names
	for i, o := range res.Outcomes {
		if !o.Applied {
			continue
		}
		rels, mine := placed[i][w]
		if !mine {
			continue
		}
		// The proposal's own title, not the model's echo of it, so the
		// review ledger names what the reduce proposed.
		title := o.Title
		if r := plan.route(o.Route); r != nil {
			title = r.Title
		}
		applied = append(applied, o)
		relsOf[o.Route] = rels
		l.Proposals = append(l.Proposals, title)
		l.Routes = append(l.Routes, o.Route)
		line := fmt.Sprintf("- applied %s: %s", o.Kind, title)
		if len(rels) > 0 {
			quoted := make([]string, len(rels))
			for i, rel := range rels {
				quoted[i] = "`" + rel + "`"
			}
			line += " (" + strings.Join(quoted, ", ") + ")"
		}
		lines = append(lines, line)
	}

	stage, forced, routed, diff, err := a.stage(ctx, plan, m, w, changed)
	if err != nil {
		l.Error = err.Error()
		return l
	}
	l.Landed = landedRules(plan, applied, diff, w.Dir)
	if a.Check != "" {
		cmd := exec.CommandContext(ctx, "sh", "-c", a.Check)
		cmd.Dir = w.Dir
		cmd.Env = review.Environ()
		cmd.Stdin = strings.NewReader(diff)
		if out, err := cmd.CombinedOutput(); err != nil {
			l.Error = fmt.Sprintf("learn.check failed (%v); the change is staged in %s: %s", err, w.Dir, strings.TrimSpace(string(out)))
			return l
		}
	}

	title := "Apply learn proposals from " + plan.Date
	// One commit per proposal, so the owner can drop one before merging and
	// each proposal gets its own verdict; the last commit also carries
	// anything the outcomes didn't name, so nothing staged is left behind.
	if err := a.commitEach(ctx, w, &l, title, applied, relsOf, stage); err != nil {
		l.Error = err.Error()
		return l
	}
	l.Commit, _ = w.Head(ctx)
	// Every routed path must be in the commit; one an ignore rule dropped
	// anyway fails the change here, named, never silently.
	if err := verifyCommitted(ctx, w, routed); err != nil {
		l.Error = err.Error()
		return l
	}
	where, err := a.Publisher.Publish(ctx, review.Change{Worktree: w, Title: title, Body: a.body(plan, m.public[w], lines, applied, forced),
		Proposals: l.Proposals})
	if err != nil {
		l.Error = err.Error()
	}
	l.Where = where
	if rerr := w.Remove(ctx, true); rerr != nil {
		fmt.Fprintf(a.out(), "recall: %v\n", rerr)
	}
	return l
}

// place says where each applied outcome landed: per outcome, the changed
// worktrees it belongs to, each with the paths it covers there, out of the
// routed paths that changed (paths). A linked proposal counts by its route's
// own files: the ones the model named, or, when it named none, the ones
// that changed. It lands nowhere when none of those changed.
// An unlinked outcome is the model's word alone: it goes where it named a
// path, or to the one changed worktree.
func place(plan *Plan, outcomes []Outcome, m mapping, changed []*review.Worktree, paths map[*review.Worktree][]string) []map[*review.Worktree][]string {
	isChanged := map[*review.Worktree]map[string]bool{}
	for _, w := range changed {
		isChanged[w] = map[string]bool{}
		for _, rel := range paths[w] {
			isChanged[w][rel] = true
		}
	}
	placed := make([]map[*review.Worktree][]string, len(outcomes))
	for i, o := range outcomes {
		if !o.Applied {
			continue
		}
		placed[i] = map[*review.Worktree][]string{}
		add := func(w *review.Worktree, p string) bool {
			rel, err := filepath.Rel(w.Dir, p)
			if err != nil || !isChanged[w][rel] {
				return false
			}
			if !slices.Contains(placed[i][w], rel) {
				placed[i][w] = append(placed[i][w], rel)
			}
			return true
		}
		r := plan.route(o.Route)
		own, settings := ownAt(r, m)
		named := false // the model named a file of the route's that changed
		for _, w := range changed {
			for _, p := range o.Paths {
				if p = review.Resolve(p); !within(p, w.Dir) {
					continue
				}
				if r == nil {
					placed[i][w] = append([]string{}, placed[i][w]...)
					add(w, p)
				} else if own(p) && add(w, p) && p != settings {
					named = true
				}
			}
			if r == nil && len(changed) == 1 {
				placed[i][w] = append([]string{}, placed[i][w]...)
			}
		}
		if r == nil || named {
			continue
		}
		files := r.Edit
		if r.Script != "" {
			files = []string{r.Script}
		}
		for _, live := range files {
			if at, w := m.at(live); w != nil {
				add(w, at)
			}
		}
	}
	return placed
}

// ownAt reports whether a worktree path is one of r's own files, and
// names the settings file the binary edits for r, as its worktree holds it.
func ownAt(r *Route, m mapping) (own func(string) bool, settings string) {
	if r == nil {
		return func(string) bool { return false }, ""
	}
	files := map[string]bool{}
	for _, live := range append(slices.Clone(r.Edit), r.Script) {
		if at, w := m.at(live); live != "" && w != nil {
			files[review.Resolve(at)] = true
		}
	}
	dir := ""
	if r.Kind == "skill" && r.Name != "" && len(r.Edit) == 1 {
		if at, w := m.at(filepath.Dir(r.Edit[0])); w != nil {
			dir = review.Resolve(at)
		}
	}
	if at, w := m.at(r.Settings); r.Settings != "" && w != nil {
		settings = review.Resolve(at)
	}
	return func(p string) bool { return files[p] || (dir != "" && within(p, dir)) }, settings
}

// routed lists the changed paths in w, relative to it, that the plan
// routed there, and which of them is learn.settings.
func (a *Applier) routed(plan *Plan, m mapping, w *review.Worktree, changed []string) (routed []string, learnSettingsRel string) {
	allowed := plan.allowed()
	settingsRels := map[string]bool{}
	if a.Settings != "" {
		if at, wt := m.at(review.Resolve(a.Settings)); wt == w {
			if rel, err := filepath.Rel(w.Dir, at); err == nil {
				learnSettingsRel = filepath.ToSlash(rel)
				settingsRels[learnSettingsRel] = true
			}
		}
	}
	for _, r := range plan.Routes {
		if r.Skip == "" && r.Settings != "" {
			if at, wt := m.at(r.Settings); wt == w {
				if rel, err := filepath.Rel(w.Dir, at); err == nil {
					settingsRels[filepath.ToSlash(rel)] = true
				}
			}
		}
	}
	for _, rel := range changed {
		if allowed(filepath.Join(w.Repo, filepath.FromSlash(rel))) || settingsRels[rel] {
			routed = append(routed, rel)
		}
	}
	return routed, learnSettingsRel
}

// stage stages the paths the plan routed in w, and returns them, the ones
// forced past an ignore rule, every routed path, and the staged diff.
func (a *Applier) stage(ctx context.Context, plan *Plan, m mapping, w *review.Worktree, changed []string) (stage, forced, routed []string, diff string, err error) {
	// Stage exactly the paths the plan routed, each forced past any ignore
	// rule, so a file the apply wrote never falls out of the change
	// silently. The one exception is an ignored learn.settings file: it is
	// likely generated, so it is never force-added, and verifyCommitted
	// fails the change naming it instead.
	routed, learnSettingsRel := a.routed(plan, m, w, changed)
	ignored, err := w.Ignored(ctx, routed)
	if err != nil {
		return nil, nil, nil, "", err
	}
	for _, rel := range routed {
		if rel == learnSettingsRel && slices.Contains(ignored, rel) {
			continue // never force-add an ignored learn.settings file
		}
		stage = append(stage, rel)
		if slices.Contains(ignored, rel) {
			forced = append(forced, rel)
		}
	}

	diff, err = w.Stage(ctx, stage)
	return stage, forced, routed, diff, err
}

// commitEach commits each applied proposal on its own in w.
func (a *Applier) commitEach(ctx context.Context, w *review.Worktree, l *Landed, title string, applied []Outcome,
	relsOf map[string][]string, stage []string) error {
	if err := w.Unstage(ctx); err != nil {
		return err
	}
	l.Commits = map[string]string{}
	staged := map[string]bool{}
	for _, rel := range stage {
		staged[rel] = true
	}
	last := ""
	carried := map[string]string{} // path -> the commit that carried it
	for i, o := range applied {
		msg := fmt.Sprintf("%s: %s", o.Kind, l.Proposals[i])
		// Only paths the vetted stage covered: an ignored learn.settings
		// file stays out of every commit, per the staging exception above.
		var rels []string
		for _, rel := range relsOf[o.Route] {
			if staged[rel] {
				rels = append(rels, rel)
			}
		}
		var rest []string
		if i == len(applied)-1 {
			rest = stage // sweep anything no outcome named; re-adds are no-ops
		}
		commit, err := w.CommitPaths(ctx, msg, rels, rest)
		if err != nil {
			return err
		}
		// A proposal all of whose files an earlier proposal's commit already
		// carried shares that commit's verdict, whatever the sweep added.
		shared, fresh := "", false
		for _, rel := range rels {
			if c := carried[rel]; c == "" {
				fresh = true
			} else if shared == "" {
				shared = c
			}
		}
		if shared != "" && (commit == "" || !fresh) {
			commit = shared
		} else if commit == "" {
			commit = last
		}
		if commit != "" {
			l.Commits[o.Route] = commit
			last = commit
			for _, rel := range rels {
				if carried[rel] == "" {
					carried[rel] = commit
				}
			}
		}
	}
	if len(applied) == 0 {
		// The model reported nothing the binary could link here; commit the
		// diff whole for the owner to read.
		if _, err := w.CommitPaths(ctx, title, nil, stage); err != nil {
			return err
		}
	}
	return nil
}

// verifyCommitted fails when a routed path is missing from w's commit.
func verifyCommitted(ctx context.Context, w *review.Worktree, routed []string) error {
	committed, err := w.Committed(ctx)
	if err != nil {
		return err
	}
	inCommit := map[string]bool{}
	for _, p := range committed {
		inCommit[p] = true
	}
	for _, rel := range routed {
		if !inCommit[rel] {
			return fmt.Errorf("%s was routed a change but is missing from the commit; the change is staged in %s", rel, w.Dir)
		}
	}
	return nil
}

// hasBullet reports whether data holds text as a top-level bullet, by the
// same scan rules sync reads targets with.
func hasBullet(data []byte, text string) bool {
	want := textHash(strings.TrimSpace(text))
	for _, b := range scanBullets(data) {
		if b.hash == want {
			return true
		}
	}
	return false
}

// hunkStart reads the new side's 1-based starting line from a @@ hunk
// header, or 0 when the header doesn't say.
func hunkStart(header string) int {
	for _, f := range strings.Fields(header) {
		if strings.HasPrefix(f, "+") {
			n, _ := strconv.Atoi(strings.TrimPrefix(strings.SplitN(f, ",", 2)[0], "+"))
			return n
		}
	}
	return 0
}

// newSidePath reads a diff's +++ header: the new side's path with git's b/
// prefix dropped, or "" for a deleted file.
func newSidePath(name string) string {
	// git ends the line with a tab when the path holds a space.
	name = strings.TrimSuffix(name, "\t")
	if unquoted, err := strconv.Unquote(name); err == nil && strings.HasPrefix(name, `"`) {
		name = unquoted
	}
	if name == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(name, "b/")
}

// addedLines reads from a unified diff the 1-based new-side line numbers
// the added lines landed on, keyed by each file's new-side path.
func addedLines(diff string) map[string]map[int]bool {
	added := map[string]map[int]bool{}
	file := ""
	line := 0
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			file, line = newSidePath(strings.TrimPrefix(l, "+++ ")), 0
		case strings.HasPrefix(l, "@@"):
			line = hunkStart(l)
		case file == "" || line == 0:
			// Between a file header and its first hunk, or a deleted file.
		case strings.HasPrefix(l, "+"):
			if added[file] == nil {
				added[file] = map[int]bool{}
			}
			added[file][line] = true
			line++
		case strings.HasPrefix(l, " "), l == "":
			// An empty line is a blank context line under diff.suppressBlankEmpty.
			line++
		}
	}
	return added
}

// landedRules reads from a change's staged diff the bullet each applied add
// or reword actually landed, keyed by route id. The apply model may tighten
// wording as it lands a rule, so a review's lineage records the text that is
// in the file, not the text the proposal carried; each added bullet goes to
// the proposal whose rule it is most like. dir is the worktree the diff was
// staged in, holding the files the diff's new side describes.
func landedRules(plan *Plan, applied []Outcome, diff, dir string) map[string]string {
	// A hunk alone can't say what an added line is: one that starts inside
	// a code fence shows only the closing fence as context, and one inside
	// frontmatter never shows the opening ---. So each changed file is
	// scanned whole, by the same line classification sync reads a target
	// with, and only the bullets on the diff's added lines count.
	byFile := addedLines(diff)
	var files []string
	for rel := range byFile {
		files = append(files, rel)
	}
	sort.Strings(files)
	var added []string
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			continue // gone from the worktree since the diff was taken
		}
		var s bulletScanner
		for i, line := range strings.Split(string(data), "\n") {
			if text, ok := s.scan(line); ok && byFile[rel][i+1] {
				added = append(added, text)
			}
		}
	}
	if len(added) == 0 {
		return nil
	}
	type pair struct {
		route *Route
		bi    int
		sim   float64
	}
	var pairs []pair
	for _, o := range applied {
		r := plan.route(o.Route)
		if r == nil || (r.Kind != "add" && r.Kind != "reword") {
			continue
		}
		for bi, text := range added {
			if sim := similarity(r.Rule, text); sim >= titleSimilarity {
				pairs = append(pairs, pair{r, bi, sim})
			}
		}
	}
	sort.SliceStable(pairs, func(a, b int) bool { return pairs[a].sim > pairs[b].sim })
	landed := map[string]string{}
	usedBullet := map[int]bool{}
	for _, p := range pairs {
		if landed[p.route.ID] == "" && !usedBullet[p.bi] {
			landed[p.route.ID] = added[p.bi]
			usedBullet[p.bi] = true
		}
	}
	if len(landed) == 0 {
		return nil
	}
	return landed
}

// body is the review's description: what was applied here, and the
// proposals behind it unless the repo is public.
func (a *Applier) body(plan *Plan, public bool, lines []string, applied []Outcome, forced []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Proposals from `recall propose` for %s, sent for review.\n\n", plan.Date)
	if len(lines) == 0 {
		b.WriteString("- the apply model reported no proposals for this repo; review the diff\n")
	}
	for _, line := range lines {
		b.WriteString(line + "\n")
	}
	if notes := a.repoNotesIn(plan, applied); len(notes) > 0 {
		fmt.Fprintf(&b, "\nRepo notes change here, each loaded only in %s sessions that start in its repo; recall changes nothing in those repos:\n", harnessList(a.NoteHarnesses))
		for _, line := range notes {
			b.WriteString(line + "\n")
		}
	}
	if len(forced) > 0 {
		b.WriteString("\nAn ignore rule matches these files; they were committed with `git add -f` so the change stays whole. Fix the ignore file if they should stay tracked:\n")
		for _, rel := range forced {
			b.WriteString("- `" + rel + "`\n")
		}
	}
	if public {
		b.WriteString("\nThis repo is public, so the proposals behind the change stay on the machine that ran the apply.\n")
		return b.String()
	}
	var blocks []string
	for _, o := range applied {
		if r := plan.route(o.Route); r != nil {
			blocks = append(blocks, r.Text)
		}
	}
	if len(blocks) > 0 {
		b.WriteString("\n<details><summary>Proposals</summary>\n\n")
		b.WriteString(strings.Join(blocks, "\n\n"))
		b.WriteString("\n\n</details>\n")
	}
	return b.String()
}

// repoNotesIn lists the repos whose repo notes the applied proposals edit.
func (a *Applier) repoNotesIn(plan *Plan, applied []Outcome) []string {
	seen := map[string]bool{}
	var out []string
	for _, o := range applied {
		r := plan.route(o.Route)
		if r == nil {
			continue
		}
		for _, path := range r.Edit {
			if remote := repoNoteRemote(a.RepoNotes, path); remote != "" && !seen[remote] {
				seen[remote] = true
				out = append(out, "- "+remote)
			}
		}
	}
	return out
}
