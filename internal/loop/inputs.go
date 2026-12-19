package loop

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
)

// RepoLayout is where the known harnesses look inside a repo.
func RepoLayout() learn.RepoLayout {
	root, rules, nested, settings := config.RepoLayout()
	return learn.RepoLayout{Root: root, Rules: rules, Nested: nested, Settings: settings}
}

// GitDirs are the review.repos entries with a separate git directory, in
// name order; git finds the rest by itself.
func GitDirs(s *config.Settings) review.GitDirs {
	var dirs []review.GitDir
	for _, name := range slices.Sorted(maps.Keys(s.Review.Repos)) {
		r := s.Review.Repos[name]
		if !r.Separate() {
			continue
		}
		dirs = append(dirs, review.GitDir{WorkTree: r.Path, Dir: r.GitDir})
	}
	return review.NewGitDirs(dirs...)
}

// Repos finds the context files of each learn.repos checkout, then the
// repo notes under learn.repo_notes. An entry that isn't a git checkout is an
// error, not a skip: a typo here would silently send a repo's lessons to
// the global files.
func Repos(ctx context.Context, env *Env) ([]learn.Repo, error) {
	var repos []learn.Repo
	dirs := GitDirs(env.Settings)
	seen := map[string]bool{}
	for _, path := range env.Settings.Learn.Repos {
		root, ok := dirs.RepoRoot(ctx, path)
		if !ok {
			return nil, fmt.Errorf("learn.repos: %s isn't in a git checkout", config.Tilde(path, env.Home))
		}
		if seen[root] {
			continue
		}
		seen[root] = true
		repo, err := learn.DiscoverRepo(ctx, dirs, root, RepoLayout())
		if err != nil {
			return nil, fmt.Errorf("learn.repos: %s: %w", config.Tilde(path, env.Home), err)
		}
		repos = append(repos, repo)
	}
	dir := RepoNotesDir(env.Settings)
	if dir == "" {
		return repos, nil
	}
	if _, ok := dirs.RepoRoot(ctx, existingAncestor(dir)); !ok {
		return nil, fmt.Errorf("learn.repo_notes: %s isn't in a git checkout, so no review could stage a change to it", config.Tilde(dir, env.Home))
	}
	notes, err := learn.DiscoverRepoNotes(dir)
	if err != nil {
		return nil, fmt.Errorf("learn.repo_notes: %w", err)
	}
	return append(repos, notes...), nil
}

// existingAncestor is dir or its nearest parent that exists, so a repo
// notes directory not made yet still finds its checkout.
func existingAncestor(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// RepoNotesDir is learn.repo_notes with symlinks resolved; "" when off.
func RepoNotesDir(s *config.Settings) string {
	dir := s.Learn.RepoNotes
	if dir == "" {
		return ""
	}
	return review.Resolve(dir)
}

// evidenceRepos are the repositories an evidence source scans: the origins
// of the learn.repos checkouts, the only repos the loop may read.
func evidenceRepos(repos []learn.Repo) []string {
	var slugs []string
	for _, r := range repos {
		if r.Remote != "" && !r.RepoNote {
			slugs = append(slugs, r.Remote)
		}
	}
	return slugs
}

// SyncedLedger loads the rule ledger against the store's newest version
// (docs/learning.md): on the reducer the local file is authoritative and is
// restored from the store when it is gone; on every other host it is a cache
// of the store's copy, so the rule ids this host shows the model are the
// reducer's.
//
// strict says a failure folding other hosts' review objects fails the run.
// The reduce and apply paths set it: both hold a proposal back when a
// pending review matches it, so a review missed there re-proposes or
// re-publishes a change that is still open for review. Map, rules sync,
// age, and reviews only read rules or refresh verdicts, so there a
// transient store error is a warning and the sync keeps what it read.
func SyncedLedger(ctx context.Context, env *Env, st store.Store, strict bool) (*learn.Ledger, error) {
	return (&inputs{env: env, st: st}).syncedLedger(ctx, strict)
}

func (in *inputs) syncedLedger(ctx context.Context, strict bool) (*learn.Ledger, error) {
	reducer, err := in.Claim(ctx)
	if err != nil {
		return nil, err
	}
	if in.readOnly {
		return learn.PeekLedger(ctx, in.st, config.LedgerPath(in.env.Home), in.env.Settings.Host, reducer)
	}
	return learn.SyncLedger(ctx, in.st, config.LedgerPath(in.env.Home), in.env.Settings.Host, reducer, strict, in.env.Log)
}

// ObserveLedger is the synced ledger, or this machine's copy when the
// store can't answer, so observe and report still run.
func ObserveLedger(ctx context.Context, env *Env, st store.Store, pending *store.Pending) (*learn.Ledger, error) {
	ledger, err := SyncedLedger(ctx, env, st, false)
	if err == nil || pending == nil {
		return ledger, err
	}
	env.emit(LedgerLocal{Err: err})
	return learn.LoadLedger(config.LedgerPath(env.Home))
}

// ObserveStore opens the store observe and report read through: on any
// kind but fs, analysis/ keys land in config.PendingDir first and pending
// is set.
func ObserveStore(ctx context.Context, env *Env) (st store.Store, pending *store.Pending, err error) {
	st, err = env.OpenStore(ctx)
	if err != nil || env.Settings.Store.Kind == "fs" {
		return st, nil, err
	}
	pending, err = store.NewPending(config.PendingDir(env.Home), config.UploadedDir(env.Home), st)
	if err != nil {
		return nil, nil, err
	}
	return pending, pending, nil
}

// memo is one value read on first use; an error is read again next time.
type memo[T any] struct {
	done bool
	v    T
}

func (m *memo[T]) get(read func() (T, error)) (T, error) {
	if !m.done {
		v, err := read()
		if err != nil {
			return v, err
		}
		m.set(v)
	}
	return m.v, nil
}

func (m *memo[T]) set(v T) { m.v, m.done = v, true }

// windowLists are every harness's observations and rule hits.
type windowLists struct {
	obs       []learn.SessionObservations
	byHarness map[string][]learn.SessionObservations
	hits      []learn.SessionHits
}

// inputs is what one exported call reads at most once.
type inputs struct {
	env    *Env
	st     store.Store
	repos  memo[[]learn.Repo]
	taken  memo[[]string]
	claim  memo[string]
	window memo[windowLists]
	// readOnly: a dry run, which loads the ledger without saving it.
	readOnly bool
}

// inputs opens the store once for one exported call.
func (e *Env) inputs(ctx context.Context) (*inputs, error) {
	st, err := CachedStore(ctx, e)
	if err != nil {
		return nil, err
	}
	return &inputs{env: e, st: st}, nil
}

// CachedStore opens the store a reduce reads through: on any kind but fs,
// analysis/ objects are read from config.PendingDir when it holds them.
// A state directory recall can't write reads the store itself.
func CachedStore(ctx context.Context, env *Env) (store.Store, error) {
	st, err := env.OpenStore(ctx)
	if err != nil || env.Settings.Store.Kind == "fs" {
		return st, err
	}
	if c, err := store.NewCache(config.PendingDir(env.Home), config.UploadedDir(env.Home), st); err == nil {
		return c, nil
	}
	return st, nil
}

func (in *inputs) Repos(ctx context.Context) ([]learn.Repo, error) {
	return in.repos.get(func() ([]learn.Repo, error) { return Repos(ctx, in.env) })
}

func (in *inputs) Taken(ctx context.Context) ([]string, error) {
	return in.taken.get(func() ([]string, error) { return takenList(ctx, in.env) })
}

func (in *inputs) Claim(ctx context.Context) (string, error) {
	return in.claim.get(func() (string, error) { return ReadClaim(ctx, in.st) })
}

// fetchClaim reads the claim again, past the memo, and keeps it.
func (in *inputs) fetchClaim(ctx context.Context) (string, error) {
	claim, err := ReadClaim(ctx, in.st)
	if err == nil {
		in.claim.set(claim)
	}
	return claim, err
}

func (in *inputs) Window(ctx context.Context) (windowLists, error) {
	return in.window.get(func() (windowLists, error) { return listWindow(ctx, in.st, in.env.Harnesses) })
}

// listWindow lists every harness's observations and rule hits.
func listWindow(ctx context.Context, st store.Store, harnesses []harness.Harness) (windowLists, error) {
	w := windowLists{byHarness: map[string][]learn.SessionObservations{}}
	for _, h := range harnesses {
		obs, err := learn.ListObservations(ctx, st, h.Name())
		if err != nil {
			return windowLists{}, err
		}
		w.byHarness[h.Name()] = obs
		w.obs = append(w.obs, obs...)
		hits, err := learn.ListHits(ctx, st, h.Name())
		if err != nil {
			return windowLists{}, err
		}
		w.hits = append(w.hits, hits...)
	}
	return w, nil
}
