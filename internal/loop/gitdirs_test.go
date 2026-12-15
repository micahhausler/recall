package loop

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/review"
)

// separateRepo commits files to a repo whose git directory is <tree>-git,
// lists it in review.repos, and returns its work tree.
func separateRepo(t *testing.T, env *Env, name string, files map[string]string) string {
	t.Helper()
	tree := filepath.Join(env.Home, name)
	for rel, text := range files {
		p := filepath.Join(tree, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := tree + "-git"
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", tree},
		{"-C", tree, "remote", "add", "origin", "https://example.com/you/" + name + ".git"},
		{"-C", tree, "add", "-A"},
		{"-C", tree, "commit", "-q", "-m", "seed"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.Rename(filepath.Join(tree, ".git"), dir); err != nil {
		t.Fatal(err)
	}
	if env.Settings.Review.Repos == nil {
		env.Settings.Review.Repos = map[string]config.ReviewRepo{}
	}
	env.Settings.Review.Repos[name] = config.ReviewRepo{Path: tree, GitDir: dir}
	return tree
}

func gitDirsFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_", "GIT_COMMITTER_"} {
		t.Setenv(k+"NAME", "you")
		t.Setenv(k+"EMAIL", "you@example.com")
	}
	f := newFixture(t, nil)
	f.env.Home = review.Resolve(f.env.Home)
	return f
}

func TestReposWithSeparateGitDirs(t *testing.T) {
	f := gitDirsFixture(t)
	app := separateRepo(t, f.env, "app", map[string]string{"CLAUDE.md": "# App\n"})
	notes := separateRepo(t, f.env, "notes", map[string]string{"README.md": "notes\n"})
	f.env.Settings.Learn.Repos = []string{app}
	f.env.Settings.Learn.RepoNotes = filepath.Join(notes, "repo-notes")

	repos, err := Repos(context.Background(), f.env)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) == 0 || repos[0].Root != app || repos[0].Remote != "example.com/you/app" ||
		strings.Join(repos[0].Paths(), ",") != filepath.Join(app, "CLAUDE.md") {
		t.Errorf("repos = %+v", repos)
	}
}

// An entry whose git directory is .git in the work tree, by default or by
// name, leaves the checkout to git, whether .git is a directory or a file.
func TestOrdinaryCheckoutNeedsNoGitDir(t *testing.T) {
	ctx := context.Background()
	f := gitDirsFixture(t)
	app := separateRepo(t, f.env, "app", map[string]string{"CLAUDE.md": "# App\n"})
	lib := separateRepo(t, f.env, "lib", map[string]string{"CLAUDE.md": "# Lib\n"})
	if err := os.Rename(app+"-git", filepath.Join(app, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, ".git"), []byte("gitdir: "+lib+"-git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.env.Settings.Learn.Repos = []string{app, lib}
	for _, gitDir := range []string{"", ".git"} {
		for _, tree := range []string{app, lib} {
			r := config.ReviewRepo{Path: tree}
			if gitDir != "" {
				r.GitDir = filepath.Join(tree, gitDir)
			}
			f.env.Settings.Review.Repos[filepath.Base(tree)] = r
		}
		if dirs := GitDirs(f.env.Settings); len(dirs) != 0 {
			t.Errorf("git_dir %q: mapped %v", gitDir, dirs)
		}
		repos, err := Repos(ctx, f.env)
		if err != nil || len(repos) != 2 || repos[0].Root != app || repos[1].Root != lib || len(repos[1].Files) != 1 {
			t.Errorf("git_dir %q: repos = %+v, %v", gitDir, repos, err)
		}
	}
}

// A merged pull request whose rule isn't on the base was closed by the
// owner in all but name, and only the repo can say so.
func TestRefreshReadsSeparateGitDir(t *testing.T) {
	f := gitDirsFixture(t)
	app := separateRepo(t, f.env, "app", map[string]string{"CLAUDE.md": "# App\n"})
	f.env.Publisher = func(string) (review.Publisher, error) {
		return &review.Fake{Verdicts: map[string]review.Verdict{"https://example.com/pr/1": review.Merged}}, nil
	}
	ledger := &learn.Ledger{Reviews: []learn.Review{{Kind: "add", Title: "x", Rule: "Run the linter before every commit.", Via: "pr",
		Where: "https://example.com/pr/1", Repo: app, Branch: "learn-x", Base: "main", Verdict: review.Pending}}}
	refreshReviews(context.Background(), f.env, ledger)
	if got := ledger.Reviews[0].Verdict; got != review.Closed {
		t.Errorf("verdict = %s, want closed", got)
	}
}

// Sessions and notes from a checkout with a separate git directory carry
// its repo.
func TestObserveScopesToSeparateGitDir(t *testing.T) {
	ctx := context.Background()
	f := gitDirsFixture(t)
	app := separateRepo(t, f.env, "app", map[string]string{"pkg/a.go": "package a\n"})
	p := &ObservePass{env: f.env, st: f.st, run: &mapRun{},
		notes:       []harness.Memory{{Path: "n.md", Project: "app", CWD: app, Name: "n", Body: "Use tabs.", Modified: time.Unix(1, 0)}},
		noteHarness: map[string]string{"n.md": "stub"}}

	m := p.mapperFor(nil, &learn.Ledger{}, nil)(f.env.Settings.Host, f.h)
	if root, remote := m.Locate(filepath.Join(app, "pkg")); root != app || remote != "example.com/you/app" {
		t.Errorf("a session is in %q, %q", root, remote)
	}

	if err := p.putNotes(ctx); err != nil {
		t.Fatal(err)
	}
	objs, err := f.st.List(ctx, "analysis/stub/memory-")
	if err != nil || len(objs) != 1 {
		t.Fatalf("notes = %v, %v", objs, err)
	}
	r, err := f.st.Get(ctx, objs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, _ := io.ReadAll(r)
	var so learn.SessionObservations
	if err := json.Unmarshal(data, &so); err != nil || so.Scope.Remote != "example.com/you/app" {
		t.Errorf("a note's scope = %+v, %v", so.Scope, err)
	}
}
