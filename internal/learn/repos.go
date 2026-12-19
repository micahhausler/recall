package learn

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/micahhausler/recall/internal/review"
)

// Repo is one checkout whose own context files proposals may land in
// (learn.repos). A lesson every session of which ran in the repo belongs in
// the repo's file, where only that repo's sessions pay for it.
type Repo struct {
	// Root is the checkout, symlinks resolved; Remote is its origin as
	// host/path, empty without one.
	Root   string
	Remote string
	Files  []RepoFile
	// Repo note marks the owner's file of rules for a repo recall doesn't
	// change (learn.repo_notes): no Root, and Remote is the repo it is for.
	RepoNote bool
}

// Name is how the reduce and the apply name the repo: its origin, or its
// checkout without one.
func (r Repo) Name(home string) string {
	if r.Remote != "" {
		return r.Remote
	}
	return homeRelative(r.Root, home)
}

// scopeID keys the sessions that load the repo's files: its checkout, or
// for a repo note, the repo it is for.
func (r Repo) scopeID() string {
	if r.RepoNote {
		return "repo note:" + r.Remote
	}
	return r.Root
}

// home says where a lesson scoped to the repo belongs.
func (r Repo) home() string {
	if r.RepoNote {
		return "its repo note"
	}
	return "that repo's own context file"
}

// RepoFile is one context file in a repo.
type RepoFile struct {
	Path string
	// Globs are the paths a path-scoped rules file applies to; empty for a
	// file the harness loads for the whole repo or directory.
	Globs []string
	// New marks a file that doesn't exist yet: the repo has no context
	// file, so this is where its first rule would go.
	New bool
}

// RepoLayout is where the harnesses look inside a repo, as slash paths
// relative to its root.
type RepoLayout struct {
	// Root are the context files a harness loads for the whole repo, in
	// the order a harness prefers them.
	Root []string
	// Rules is the directory of path-scoped rules files.
	Rules string
	// Nested are the names of a directory's own context file.
	Nested []string
	// Settings is the repo's harness settings file.
	Settings string
}

// nestedDepth is how far below the root a directory's own CLAUDE.md or
// AGENTS.md is looked for.
const nestedDepth = 3

// DiscoverRepo finds a checkout's tracked context files: the root files a
// harness loads at launch, path-scoped rules under the rules directory,
// and a directory's own context file a few levels down. Only files git
// tracks count: review stages edits in a worktree, where an untracked or
// ignored file doesn't exist, and a checkout at ~ would otherwise pull in
// every context file under the home directory. Two names for one file,
// such as a symlink, count once. A repo with no root file offers a new
// first root file, unless an untracked file already sits there.
func DiscoverRepo(ctx context.Context, dirs review.GitDirs, root string, layout RepoLayout) (Repo, error) {
	root = review.Resolve(root)
	repo := Repo{Root: root}
	if _, remote := LocateCheckout("", dirs)(root); remote != "" {
		repo.Remote = remote
	}
	tracked, err := dirs.Tracked(ctx, root)
	if err != nil {
		return repo, err
	}
	seen := map[string]bool{}
	add := func(path string, globs []string) {
		real := review.Resolve(path)
		// A link out of the checkout names a file that isn't this repo's.
		if seen[real] || !within(real, root) {
			return
		}
		seen[real] = true
		repo.Files = append(repo.Files, RepoFile{Path: real, Globs: globs})
	}
	isTracked := map[string]bool{}
	for _, rel := range tracked {
		isTracked[rel] = true
	}
	for _, name := range layout.Root {
		name = filepath.FromSlash(name)
		path := filepath.Join(root, name)
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && isTracked[name] {
			add(path, nil)
		}
	}
	if len(repo.Files) == 0 && len(layout.Root) > 0 {
		path := filepath.Join(root, filepath.FromSlash(layout.Root[0]))
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			repo.Files = append(repo.Files, RepoFile{Path: path, New: true})
		}
	}

	rules := filepath.FromSlash(layout.Rules) + string(filepath.Separator)
	var scoped, nested []string
	for _, rel := range tracked {
		path := filepath.Join(root, rel)
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
			continue
		}
		switch {
		case layout.Rules != "" && strings.HasPrefix(rel, rules) && strings.HasSuffix(rel, ".md"):
			scoped = append(scoped, path)
		case nestedContextFile(rel, layout.Nested):
			nested = append(nested, path)
		}
	}
	sort.Strings(scoped)
	for _, path := range scoped {
		add(path, ruleGlobs(path))
	}
	sort.Strings(nested)
	for _, path := range nested {
		add(path, nil)
	}
	return repo, nil
}

// nestedContextFile says whether rel, a tracked path, is a directory's own
// context file, one of names, below the root: no deeper than nestedDepth
// directories, and outside hidden, node_modules, and vendor directories.
func nestedContextFile(rel string, names []string) bool {
	if !slices.Contains(names, filepath.Base(rel)) {
		return false
	}
	dirs := strings.Split(filepath.Dir(rel), string(filepath.Separator))
	if dirs[0] == "." || len(dirs) > nestedDepth {
		return false
	}
	for _, d := range dirs {
		if strings.HasPrefix(d, ".") || d == "node_modules" || d == "vendor" {
			return false
		}
	}
	return true
}

// ruleGlobs reads the paths a rules file's frontmatter scopes it to: an
// inline list or a block list under "paths:". A file with no frontmatter, or
// none the harness would read, applies everywhere and returns nothing.
func ruleGlobs(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	var globs []string
	inPaths := false
	clean := func(s string) string { return strings.Trim(strings.TrimSpace(s), `"'`) }
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			break
		}
		if rest, ok := strings.CutPrefix(trimmed, "paths:"); ok {
			inPaths = true
			rest = strings.TrimSpace(rest)
			rest = strings.TrimSuffix(strings.TrimPrefix(rest, "["), "]")
			for _, g := range strings.Split(rest, ",") {
				if g = clean(g); g != "" {
					globs = append(globs, g)
				}
			}
			continue
		}
		if item, ok := strings.CutPrefix(trimmed, "- "); ok && inPaths {
			if g := clean(item); g != "" {
				globs = append(globs, g)
			}
			continue
		}
		if trimmed != "" {
			inPaths = false
		}
	}
	return globs
}

// file returns the repo's context file at path, if it has one.
func (r Repo) file(path string) *RepoFile {
	for i := range r.Files {
		if r.Files[i].Path == path {
			return &r.Files[i]
		}
	}
	return nil
}

// holds reports whether a session's repo key, a Scope.Key, names this repo:
// the same origin, or the same path on this machine.
func (r Repo) holds(key, home string) bool {
	if key == "" {
		return false
	}
	if review.SameRemote(r.Remote, key) {
		return true
	}
	if r.RepoNote {
		return false
	}
	return review.Resolve(ExpandScopePath(key, home)) == r.Root
}

// Paths lists the repo's existing context files, for the rule ledger.
func (r Repo) Paths() []string {
	var out []string
	for _, f := range r.Files {
		if !f.New {
			out = append(out, f.Path)
		}
	}
	return out
}

// Scoping says which sessions a target's rules apply to: a repo's file to
// the sessions that ran in that repo, and any other target to all of them.
type Scoping struct {
	Repos []Repo
	Home  string
	// Readers maps each enabled harness to the files it loads, as
	// Gates.Readers does. A rule in a file outside every repo then applies
	// only to the sessions of a harness that loads the file.
	Readers map[string][]string
}

// Loads reports whether a session of harness had target in its context.
// A repo's file is left to Applies. With fewer than two harnesses, a
// harness whose files aren't known, or a file no harness here loads, every
// file counts as loaded.
func (s *Scoping) Loads(harness string, r Rule) bool {
	target := r.Target
	if s == nil || len(s.Readers) < 2 || r.Repo != "" || repoOf(s.Repos, target) != nil {
		return true
	}
	files := s.Readers[harness]
	if len(files) == 0 {
		return true
	}
	// a target another machine wrote: the same file under this home
	target = normReader(underHome(target, s.Home), s.Home)
	reads := func(files []string) bool {
		return slices.ContainsFunc(files, func(f string) bool { return normReader(f, s.Home) == target })
	}
	if reads(files) {
		return true
	}
	for _, other := range s.Readers {
		if reads(other) {
			return false
		}
	}
	return true
}

// repoOf returns the repo whose context file path is, or nil for a global
// target.
func repoOf(repos []Repo, path string) *Repo {
	for i := range repos {
		if repos[i].file(path) != nil {
			return &repos[i]
		}
	}
	return nil
}

// AppliesRule reports whether r applies to a session with scope sc: by
// the repo's origin when the ledger names it, else by r's target.
func (s *Scoping) AppliesRule(r Rule, sc Scope) bool {
	if s == nil || r.Repo == "" {
		return s.Applies(r.Target, sc)
	}
	key := sc.Key()
	if review.SameRemote(r.Repo, key) {
		return true
	}
	// A session with no origin still ran in this machine's checkout of it.
	for _, repo := range s.Repos {
		if !repo.RepoNote && review.SameRemote(repo.Remote, r.Repo) && repo.holds(key, s.Home) {
			return true
		}
	}
	return false
}

// TagRepos names, on each rule whose target is a listed repo's file here,
// that repo's origin, so another machine can scope the rule by origin. A target under another machine's home is read
// under this one's.
func TagRepos(rules []Rule, repos []Repo, home string) {
	for i := range rules {
		r := &rules[i]
		repo := repoOf(repos, r.Target)
		target := r.Target
		if repo == nil {
			if local := underHome(r.Target, home); local != r.Target {
				target = review.Resolve(local)
				repo = repoOf(repos, target)
			}
		}
		if repo == nil || repo.Remote == "" {
			continue
		}
		r.Repo = repo.Remote
	}
}

// Applies reports whether a rule in target applies to a session with scope
// sc.
func (s *Scoping) Applies(target string, sc Scope) bool {
	if s == nil {
		return true
	}
	repo := repoOf(s.Repos, target)
	if repo == nil {
		// A target another machine wrote: the same file under this home.
		if local := underHome(target, s.Home); local != target {
			repo = repoOf(s.Repos, review.Resolve(local))
		}
	}
	if repo == nil {
		return true
	}
	return repo.holds(sc.Key(), s.Home)
}

// underHome is a path under another machine's home directory as it reads
// under home; any other path is returned as it is.
func underHome(path, home string) string {
	if home == "" || path == home || strings.HasPrefix(path, home+string(filepath.Separator)) {
		return path
	}
	if loc := homeDirRE.FindStringIndex(path); loc != nil && loc[0] == 0 && loc[1] < len(path) && path[loc[1]] == filepath.Separator {
		return home + path[loc[1]:]
	}
	return path
}

// scopeRepo is the listed repo a proposal's placement is scoped to, and the
// file that scopes it there, or nil for a global placement: the target
// itself when it is a repo's context file, and for a graduate, the context
// file of the ledger rule it replaces, which is also where its enforcement
// goes.
func scopeRepo(p Proposal, target string, repos []Repo, rules []Rule) (*Repo, string) {
	switch p.Kind {
	case "add", "reword":
		return repoOf(repos, target), target
	case "skill":
		// A skill is scoped by the file it changes; a new skill with only a
		// name goes to learn.skills, which no repo scopes.
		if strings.TrimSpace(p.Target) == "" {
			return nil, ""
		}
		for i := range repos {
			if !repos[i].RepoNote && within(target, repos[i].Root) {
				return &repos[i], target
			}
		}
	case "graduate":
		for i := range rules {
			if rules[i].ID == p.Replaces {
				at := review.Resolve(rules[i].Target)
				return repoOf(repos, at), at
			}
		}
	}
	return nil, ""
}

// scopeProblem says why a proposal can't go to its repo-scoped place, if it
// can't: a rule in a repo's own file, or enforcement in a repo's own
// settings, must rest only on sessions that ran in that repo, by the reduce
// run's evidence record.
func scopeProblem(p Proposal, target string, repos []Repo, e RunEvidence, home string, rules []Rule) string {
	repo, at := scopeRepo(p, target, repos, rules)
	if repo == nil {
		return ""
	}
	if repo.RepoNote && p.Kind == "graduate" {
		return fmt.Sprintf("its rule lives in the repo note for %s, and recall changes nothing in that repo, its settings included", repo.Remote)
	}
	target = at
	refs := e.sessions(p.Candidates)
	if len(refs) == 0 {
		return fmt.Sprintf("it targets %s but cites no sessions the binary can place in that repo", target)
	}
	for _, ref := range refs {
		if !repo.holds(ref.Repo, home) {
			where := ref.Repo
			if where == "" {
				where = "outside any repo"
			}
			return fmt.Sprintf("it targets %s but cites session %s, which ran in %s", target, shortSession(ref.Session), where)
		}
	}
	return ""
}

// narrowScope names the one listed repo all of a global add's evidence comes
// from, if there is one: the rule would hold in that repo's own file and
// cost nothing elsewhere.
func narrowScope(p Proposal, target string, repos []Repo, e RunEvidence, home string) *Repo {
	if p.Kind != "add" || repoOf(repos, target) != nil {
		return nil
	}
	refs := e.sessions(p.Candidates)
	if len(refs) == 0 {
		return nil
	}
	for i := range repos {
		if repos[i].RepoNote && repos[i].Files[0].New {
			continue // offered by this reduce alone, so the apply can't see it
		}
		all := true
		for _, ref := range refs {
			all = all && repos[i].holds(ref.Repo, home)
		}
		if all {
			return &repos[i]
		}
	}
	return nil
}
