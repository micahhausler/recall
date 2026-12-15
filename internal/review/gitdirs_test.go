package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// separateRepo turns a clone into a work tree with no .git, whose git
// directory sits beside it, and returns both.
func separateRepo(t *testing.T) (tree string, dirs GitDirs) {
	t.Helper()
	tree = clone(t)
	dir := filepath.Join(filepath.Dir(tree), "dotfiles.git")
	if err := os.Rename(filepath.Join(tree, ".git"), dir); err != nil {
		t.Fatal(err)
	}
	return tree, NewGitDirs(GitDir{WorkTree: tree, Dir: dir})
}

// at runs git on the separate repo, the way the owner's alias does.
func at(t *testing.T, g GitDirs, args ...string) string {
	t.Helper()
	return run(t, g[0].WorkTree, append([]string{"--git-dir", g[0].Dir, "--work-tree", g[0].WorkTree}, args...)...)
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantRoot(t *testing.T, name string, g GitDirs, path, want string) {
	t.Helper()
	if root, ok := g.RepoRoot(context.Background(), path); root != want || ok != (want != "") {
		t.Errorf("%s: RepoRoot(%s) = %q, %v; want %q", name, path, root, ok, want)
	}
}

func TestRepoRootSeparateGitDir(t *testing.T) {
	tree, g := separateRepo(t)
	wantRoot(t, "unlisted", nil, filepath.Join(tree, "CLAUDE.md"), "")
	for _, p := range []string{"", "CLAUDE.md", "skills/new/SKILL.md"} {
		wantRoot(t, "listed", g, filepath.Join(tree, p), tree)
	}
	wantRoot(t, "beside it", g, filepath.Join(filepath.Dir(tree), "x.md"), "")

	nested := filepath.Join(tree, "src", "app")
	put(t, filepath.Join(nested, "a.md"), "a\n")
	run(t, nested, "init", "-q")
	wantRoot(t, "a nested repo", g, filepath.Join(nested, "a.md"), nested)

	linked := filepath.Join(tree, "state", "wt")
	at(t, g, "worktree", "add", "-q", "-b", "x", linked)
	wantRoot(t, "a linked worktree inside it", g, filepath.Join(linked, "CLAUDE.md"), linked)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tree, link); err != nil {
		t.Fatal(err)
	}
	dirLink := link + ".git"
	if err := os.Symlink(g[0].Dir, dirLink); err != nil {
		t.Fatal(err)
	}
	wantRoot(t, "symlinks", NewGitDirs(GitDir{WorkTree: link, Dir: dirLink}), filepath.Join(link, "CLAUDE.md"), tree)

	// A plain repo around the listed tree never answers for it.
	outer := filepath.Dir(tree)
	run(t, outer, "init", "-q")
	wantRoot(t, "inside an outer repo", g, filepath.Join(tree, "CLAUDE.md"), tree)
	wantRoot(t, "the outer repo", g, filepath.Join(outer, "x.md"), outer)
	for name, dir := range map[string]string{"a missing git dir": filepath.Join(outer, "gone"), "a wrong git dir": nested} {
		wantRoot(t, name, NewGitDirs(GitDir{WorkTree: tree, Dir: dir}), filepath.Join(tree, "CLAUDE.md"), "")
	}
	gone := filepath.Join(outer, "gone")
	wantRoot(t, "a missing work tree", NewGitDirs(GitDir{WorkTree: gone, Dir: g[0].Dir}), filepath.Join(gone, "x.md"), "")

	// The listed git dir wins over a .git that appears later.
	run(t, tree, "init", "-q")
	if files, err := g.Tracked(context.Background(), tree); err != nil || strings.Join(files, ",") != "CLAUDE.md" {
		t.Errorf("tracked = %v, %v", files, err)
	}
}

// A repo git can't read isn't part of the listed tree around it: its files
// would go out in the wrong repo.
func TestRepoRootUnreadableNestedRepo(t *testing.T) {
	tree, g := separateRepo(t)
	for name, make := range map[string]func(git string){
		"dangling": func(git string) { put(t, git, "gitdir: "+filepath.Join(tree, "gone")+"\n") },
		"empty": func(git string) {
			if err := os.MkdirAll(git, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"corrupt": func(git string) { put(t, filepath.Join(git, "HEAD"), "junk\n") },
	} {
		nested := filepath.Join(tree, "src", name)
		put(t, filepath.Join(nested, "pkg", "a.md"), "a\n")
		make(filepath.Join(nested, ".git"))
		for _, p := range []string{"pkg/a.md", "new.md", "new/SKILL.md", ""} {
			wantRoot(t, name, g, filepath.Join(nested, p), "")
		}
		wantRoot(t, "beside "+name, g, filepath.Join(tree, "src", "b.md"), tree)
	}
}

// Two spellings of one directory are one checkout, as macOS has them. A
// link that skips Resolve stands in for the second spelling here.
func TestSameDir(t *testing.T) {
	tree, g := separateRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tree, link); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(tree, "gone")
	for _, tc := range []struct {
		a, b string
		want bool
	}{{tree, link, true}, {gone, gone, true}, {tree, filepath.Dir(tree), false}, {tree, gone, false}, {"", tree, false}} {
		if got := SameDir(tc.a, tc.b); got != tc.want {
			t.Errorf("SameDir(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
	other := GitDirs{{WorkTree: link, Dir: g[0].Dir}}
	wantRoot(t, "another spelling", other, filepath.Join(tree, "CLAUDE.md"), tree)
	if err := other.Check(context.Background(), link); err != nil {
		t.Errorf("Check(%s) = %v", link, err)
	}
}

func TestIgnoredLiveSeparateGitDir(t *testing.T) {
	ctx := context.Background()
	tree, g := separateRepo(t)
	put(t, filepath.Join(g[0].Dir, "info", "exclude"), "*\n")
	if !g.IgnoredLive(ctx, filepath.Join(tree, "new.json")) {
		t.Error("a path the git dir's exclude file matches isn't ignored")
	}
	if g.IgnoredLive(ctx, filepath.Join(tree, "CLAUDE.md")) {
		t.Error("a tracked file is ignored")
	}
}

// The whole cycle on a separate git dir leaves the live tree alone, and
// core.bare, which git clone --bare sets, changes nothing.
func TestWorktreeSeparateGitDir(t *testing.T) {
	for _, bare := range []string{"false", "true"} {
		t.Run("bare "+bare, func(t *testing.T) {
			ctx := context.Background()
			tree, g := separateRepo(t)
			run(t, tree, "config", "--file", filepath.Join(g[0].Dir, "config"), "core.bare", bare)
			commit := func(branch string) Published {
				w, err := g.AddWorktree(ctx, tree, filepath.Join(t.TempDir(), "wt"), branch)
				if err != nil {
					t.Fatal(err)
				}
				if st, err := os.Lstat(filepath.Join(w.Dir, ".git")); err != nil || !st.Mode().IsRegular() {
					t.Fatalf("the worktree's .git isn't a file: %v", err)
				}
				put(t, filepath.Join(w.Dir, "CLAUDE.md"), "# rules\n\n- one\n- The rule from "+branch+" here.\n")
				if changed, err := w.Changed(ctx); err != nil || strings.Join(changed, ",") != "CLAUDE.md" {
					t.Errorf("changed = %v, %v", changed, err)
				}
				head, err := w.CommitPaths(ctx, branch, []string{"CLAUDE.md"}, nil)
				if err != nil || head == "" {
					t.Fatalf("commit %q, %v", head, err)
				}
				if err := w.Remove(ctx, true); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(w.Dir); !os.IsNotExist(err) {
					t.Error("the worktree is still there")
				}
				return Published{Repo: tree, Branch: branch, Base: w.Base, Commit: head}
			}
			kept, merged, dropped := commit("learn-a"), commit("learn-b"), commit("learn-c")
			if live, _ := os.ReadFile(filepath.Join(tree, "CLAUDE.md")); string(live) != "# rules\n\n- one\n" {
				t.Errorf("the live file changed: %q", live)
			}
			if st := at(t, g, "status", "--porcelain"); st != "" {
				t.Errorf("the live tree isn't clean: %s", st)
			}
			if _, err := os.Lstat(filepath.Join(tree, ".git")); !os.IsNotExist(err) {
				t.Error("a .git appeared in the work tree")
			}
			at(t, g, "merge", "-q", "--no-edit", "learn-b")
			at(t, g, "branch", "-q", "-D", "learn-c")
			b := Branch{Git: g}
			for _, tc := range []struct {
				p    Published
				want Verdict
			}{{kept, Pending}, {merged, Merged}, {dropped, Closed}} {
				if v, _, err := b.Verdict(ctx, tc.p); err != nil || v != tc.want {
					t.Errorf("%s: %s, %v; want %s", tc.p.Branch, v, err, tc.want)
				}
			}
			if landed, ok := g.RuleLanded(ctx, merged, "The rule from learn-b here.", MergeRange{}); !landed || !ok {
				t.Errorf("merged rule: landed %v, ok %v", landed, ok)
			}
			if landed, ok := g.RuleLanded(ctx, dropped, "Nothing like any of it at all.", MergeRange{}); landed || !ok {
				t.Errorf("dropped rule: landed %v, ok %v", landed, ok)
			}

			w, err := g.AddWorktree(ctx, tree, filepath.Join(t.TempDir(), "wt"), "learn-d")
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Remove(ctx, false); err != nil || g.exists(ctx, tree, "refs/heads/learn-d") {
				t.Errorf("remove left the branch, or failed: %v", err)
			}
		})
	}
}

// With extensions.worktreeConfig on, a shared core.bare or core.worktree
// reaches linked worktrees, and git would refuse or edit the live tree.
// AddWorktree refuses instead and leaves nothing behind.
func TestAddWorktreeRefusesSharedCoreSettings(t *testing.T) {
	for _, key := range []string{"core.bare", "core.worktree"} {
		t.Run(key, func(t *testing.T) {
			ctx := context.Background()
			tree, g := separateRepo(t)
			value := map[string]string{"core.bare": "true", "core.worktree": tree}[key]
			shared := []string{"config", "--file", filepath.Join(g[0].Dir, "config")}
			run(t, tree, append(shared, key, value)...)
			run(t, tree, append(shared, "extensions.worktreeConfig", "true")...)
			dir := filepath.Join(t.TempDir(), "wt")
			if _, err := g.AddWorktree(ctx, tree, dir, "learn-x"); err == nil || !strings.Contains(err.Error(), "config.worktree") {
				t.Fatalf("err = %v, want the config it needs moved", err)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) || g.exists(ctx, tree, "refs/heads/learn-x") {
				t.Error("the refused worktree or its branch is still there")
			}

			// git's own fix: the setting belongs to the main worktree's file.
			run(t, tree, "--git-dir", g[0].Dir, "config", "--worktree", key, value)
			run(t, tree, append(shared, "--unset", key)...)
			if _, err := g.AddWorktree(ctx, tree, dir, "learn-x"); err != nil {
				t.Errorf("after moving %s: %v", key, err)
			}
		})
	}
}

// A repo git can't read has no verdict: not deleted, not unlisted, and not
// when a repo around it would answer.
func TestBranchVerdictUnreadableRepo(t *testing.T) {
	ctx := context.Background()
	tree, g := separateRepo(t)
	p := Published{Repo: tree, Branch: "learn-x", Base: "origin/main", Commit: at(t, g, "rev-parse", "HEAD")}
	check := func(name string, b Branch, p Published) {
		t.Helper()
		if v, _, err := b.Verdict(ctx, p); err == nil || v != "" {
			t.Errorf("%s: verdict %q, %v; want an error", name, v, err)
		}
	}
	check("unlisted", Branch{}, p)
	if _, _, err := (Branch{}).Verdict(ctx, p); !strings.Contains(err.Error(), "restore the checkout, or its review.repos entry") {
		t.Errorf("the error names no fix: %v", err)
	}
	gone := p
	gone.Repo = filepath.Join(t.TempDir(), "gone")
	check("deleted", Branch{}, gone)
	run(t, filepath.Dir(tree), "init", "-q", "-b", "main")
	run(t, filepath.Dir(tree), "commit", "-q", "--allow-empty", "-m", "outer")
	p.Base = "main"
	check("unlisted inside another repo", Branch{}, p)
	if landed, ok := GitDirs(nil).RuleLanded(ctx, p, "one", MergeRange{}); landed || ok {
		t.Errorf("unreadable repo: landed %v, ok %v; want nothing checked", landed, ok)
	}
}
