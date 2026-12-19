// Package review stages an edit for the owner's review: a fresh git
// worktree per repo, a commit on a new branch, and a Publisher that hands
// the branch over (a pull request, or the branch left in place). Nothing
// here writes a live file; every edit lands in a worktree first.
// Each proposal is one commit, and the publishers are pr and branch.
package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// git runs git in dir with stdin and returns its trimmed stdout. A failure
// carries git's stderr.
func git(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	out, err := gitRaw(ctx, dir, stdin, args...)
	return strings.TrimSpace(out), err
}

// gitRaw is git with stdout as written, for output where leading
// whitespace means something.
func gitRaw(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	return gitEnv(ctx, dir, stdin, nil, args...)
}

// repoVars are the variables that tell git which repository, index, or
// object store to use, whatever directory it runs in. git exports them to
// hooks and to rebase -x, so recall run from one would inherit them.
var repoVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_PREFIX"}

// Environ is the process's environment less repoVars, plus env: what a
// command that works on the repository it runs in gets. Where a key
// repeats, env wins.
func Environ(env ...string) []string {
	kept := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(repoVars, k)
	})
	return append(kept, env...)
}

// pathspecsOff turns off the pathspec switches the environment may carry:
// every path recall hands git names one file.
var pathspecsOff = []string{"GIT_GLOB_PATHSPECS=0", "GIT_NOGLOB_PATHSPECS=0", "GIT_ICASE_PATHSPECS=0", "GIT_LITERAL_PATHSPECS=0"}

// gitEnv is gitRaw with env added to Environ, and pathspecsOff.
func gitEnv(ctx context.Context, dir, stdin string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(Environ(env...), pathspecsOff...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(errOut.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), detail)
	}
	return out.String(), nil
}

// configEnv returns env that hands git the given config pairs for one
// process, the way -c does but out of argv: GIT_CONFIG_COUNT and its
// numbered keys and values, after any the environment already carries.
// Later pairs win, and these outrank every config file.
func configEnv(pairs ...[2]string) []string {
	n := 0
	if v, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT")); err == nil && v > 0 {
		n = v
	}
	env := make([]string, 0, 2*len(pairs)+1)
	for _, kv := range pairs {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, kv[1]))
		n++
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n))
}

// Resolve returns path with symlinks evaluated, for a path that need not
// exist yet: the nearest existing ancestor is resolved and the rest kept.
func Resolve(path string) string {
	path = filepath.Clean(path)
	var rest []string
	for p := path; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				real = filepath.Join(real, rest[i])
			}
			return real
		}
		if filepath.Dir(p) == p {
			return path
		}
		rest = append(rest, filepath.Base(p))
	}
}

// Worktree is one repo's staged checkout on a new branch.
type Worktree struct {
	// Repo is the live checkout; Dir is the worktree edits go to.
	Repo, Dir string
	Branch    string
	// Remote is "origin" when the repo has one, else empty; Base is the ref
	// the branch starts from, like origin/main.
	Remote, Base string
	// AuthorName and AuthorEmail, when both are set, author and commit
	// the worktree's commits in place of the machine's git identity: the
	// bot a publisher opens the pull request as, so the commits match it.
	AuthorName, AuthorEmail string
	// start is the commit the branch started from, for Committed.
	start string
	// dirs say where Repo's git directory is, for Remove.
	dirs GitDirs
}

// commitEnv is the environment a commit runs with: nothing, or the
// worktree's own author. A commit made as someone else is never signed
// with the machine owner's key, which would vouch for an author it isn't.
func (w *Worktree) commitEnv() []string {
	if w.AuthorName == "" || w.AuthorEmail == "" {
		return nil
	}
	env := []string{
		"GIT_AUTHOR_NAME=" + w.AuthorName, "GIT_AUTHOR_EMAIL=" + w.AuthorEmail,
		"GIT_COMMITTER_NAME=" + w.AuthorName, "GIT_COMMITTER_EMAIL=" + w.AuthorEmail,
	}
	return append(env, configEnv([2]string{"commit.gpgsign", "false"})...)
}

// AddWorktree fetches root's origin, when it has one, and checks out a new
// branch at dir from origin's default branch, or from HEAD without an
// origin. A branch that already exists, here or on origin, is an error:
// it is an earlier apply's, waiting for review.
func (g GitDirs) AddWorktree(ctx context.Context, root, dir, branch string) (*Worktree, error) {
	w := &Worktree{Repo: root, Dir: dir, Branch: branch, Base: "HEAD", dirs: g}
	remotes, err := g.git(ctx, root, "remote")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", root, err)
	}
	for r := range strings.FieldsSeq(remotes) {
		if r == "origin" {
			w.Remote = r
		}
	}
	if w.Remote != "" {
		if _, err := g.git(ctx, root, "fetch", "-q", w.Remote); err != nil {
			return nil, fmt.Errorf("%s: %w", root, err)
		}
		w.Base = g.defaultBranch(ctx, root, w.Remote)
		if g.exists(ctx, root, "refs/remotes/"+w.Remote+"/"+branch) {
			return nil, fmt.Errorf("%s: branch %s already exists on %s; review or delete it first", root, branch, w.Remote)
		}
	}
	if g.exists(ctx, root, "refs/heads/"+branch) {
		return nil, fmt.Errorf("%s: branch %s already exists; review or delete it first", root, branch)
	}
	if err := ctx.Err(); err != nil {
		// A lookup that ctx stopped reads as no branch.
		return nil, fmt.Errorf("%s: %w", root, err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	_, statErr := os.Lstat(dir)
	if _, err := g.git(ctx, root, "worktree", "add", "-q", "--no-track", "-b", branch, dir, w.Base); err != nil {
		g.undoAdd(context.WithoutCancel(ctx), root, dir, branch, w.Base, os.IsNotExist(statErr))
		return nil, fmt.Errorf("%s: %w", root, err)
	}
	w.Dir = Resolve(dir)
	// With extensions.worktreeConfig on, a core.worktree or core.bare in the
	// shared config reaches this worktree too: git would edit the live tree,
	// or refuse to run.
	if err := GitDirs(nil).Check(ctx, w.Dir); err != nil {
		return nil, errors.Join(fmt.Errorf("%s: git can't use a linked worktree of it; move core.bare and core.worktree to its config.worktree (git help worktree): %w", root, err),
			w.Remove(context.WithoutCancel(ctx), false))
	}
	w.start, err = git(ctx, w.Dir, "", "rev-parse", "HEAD")
	if err != nil {
		return nil, errors.Join(err, w.Remove(context.WithoutCancel(ctx), false))
	}
	if w.Base == "HEAD" {
		// Record the branch by name: a verdict read later mustn't depend
		// on what is checked out then.
		if b, err := g.git(ctx, root, "symbolic-ref", "-q", "--short", "HEAD"); err == nil && b != "" {
			w.Base = b
		}
	}
	return w, nil
}

// undoAdd removes what a failed worktree add left, so a retry can add the
// branch again: the worktree, which a stopped add leaves locked, when the
// add made its directory, and the branch while it holds no commit beyond
// base.
func (g GitDirs) undoAdd(ctx context.Context, root, dir, branch, base string, madeDir bool) {
	if madeDir {
		_, _ = g.git(ctx, root, "worktree", "remove", "--force", "--force", dir)
	}
	if n, err := g.git(ctx, root, "rev-list", "--count", base+"..refs/heads/"+branch); err == nil && n == "0" {
		_, _ = g.git(ctx, root, "branch", "-q", "-D", branch)
	}
}

// defaultBranch is the remote's HEAD, like origin/main: as recorded
// locally, or as the remote answers when the record is missing or names a
// branch that is gone, then origin/main or origin/master.
func (g GitDirs) defaultBranch(ctx context.Context, root, remote string) string {
	if ref, err := g.git(ctx, root, "symbolic-ref", "-q", "--short", "refs/remotes/"+remote+"/HEAD"); err == nil && ref != "" &&
		g.exists(ctx, root, "refs/remotes/"+ref) {
		return ref
	}
	// Unrecorded, or naming a branch renamed away: ask the remote.
	if out, err := g.git(ctx, root, "ls-remote", "--symref", remote, "HEAD"); err == nil {
		for line := range strings.Lines(out) {
			b, ok := strings.CutPrefix(strings.TrimSuffix(strings.TrimSpace(line), "\tHEAD"), "ref: refs/heads/")
			if ok && g.exists(ctx, root, "refs/remotes/"+remote+"/"+b) {
				return remote + "/" + b
			}
		}
	}
	for _, b := range []string{"main", "master"} {
		if g.exists(ctx, root, "refs/remotes/"+remote+"/"+b) {
			return remote + "/" + b
		}
	}
	return "HEAD"
}

// BaseBranch is Base without the remote, like main: the branch a pull
// request merges into.
func (w *Worktree) BaseBranch() string {
	if w.Remote != "" {
		return strings.TrimPrefix(w.Base, w.Remote+"/")
	}
	return w.Base
}

// Changed lists the paths, relative to the worktree, that differ from the
// branch's start: edited, added, or deleted, untracked files included.
func (w *Worktree) Changed(ctx context.Context) ([]string, error) {
	// An ignored file present was written since the worktree was added,
	// by a git hook then or by this apply; --ignored lists it with the rest.
	out, err := gitRaw(ctx, w.Dir, "", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored")
	if err != nil {
		return nil, err
	}
	var paths []string
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		paths = append(paths, e[3:])
		if e[0] == 'R' || e[0] == 'C' {
			i++ // a rename or copy is followed by its source path
		}
	}
	return paths, nil
}

// Ignored returns the subset of paths, relative to the worktree, that an
// ignore rule matches and the index doesn't already track.
func (w *Worktree) Ignored(ctx context.Context, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	cmd := exec.CommandContext(ctx, "git", "check-ignore", "-z", "--stdin")
	cmd.Dir = w.Dir
	cmd.Env = append(Environ(), pathspecsOff...)
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		err = nil // no path is ignored
	}
	if err != nil {
		detail := strings.TrimSpace(errOut.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("git check-ignore: %s", detail)
	}
	var ignored []string
	for _, p := range strings.Split(out.String(), "\x00") {
		if p != "" {
			ignored = append(ignored, p)
		}
	}
	return ignored, nil
}

// Stage stages exactly the given paths, relative to the worktree, and
// returns the staged diff, for a check to read. Each path is forced past
// any ignore rule, so a file the apply wrote never falls out of the change
// silently; Ignored says which paths that force mattered for.
func (w *Worktree) Stage(ctx context.Context, paths []string) (string, error) {
	if len(paths) > 0 {
		args := append([]string{"--literal-pathspecs", "add", "-f", "--"}, paths...)
		if _, err := git(ctx, w.Dir, "", args...); err != nil {
			return "", err
		}
	}
	// The diff is parsed, so the owner's diff config stays out of it.
	return gitRaw(ctx, w.Dir, "", "diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-color",
		"--src-prefix=a/", "--dst-prefix=b/")
}

// Unstage empties the index, so commits can be built path by path after
// Stage read the whole diff.
func (w *Worktree) Unstage(ctx context.Context) error {
	_, err := git(ctx, w.Dir, "", "reset", "-q")
	return err
}

// Committed lists the paths, relative to the worktree, that the branch's
// commits touch since its base, across every commit the apply made.
func (w *Worktree) Committed(ctx context.Context) ([]string, error) {
	base := w.start
	if base == "" {
		base = w.Base // a worktree rebuilt from its fields, not AddWorktree
	}
	// The -- keeps a path named like a revision from making HEAD ambiguous,
	// and a moved file is two paths.
	out, err := gitRaw(ctx, w.Dir, "", "diff", "--name-only", "--no-renames", "-z", base, "HEAD", "--")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// CommitPaths stages the changes under rels plus rest and commits them with
// msg. It returns the new commit, or "" when nothing was left to stage,
// which happens when an earlier commit already carried the same file. Each
// path is forced past any ignore rule, like Stage: callers pass only paths
// a Stage already vetted, so a file the apply wrote never falls out of a
// commit silently.
func (w *Worktree) CommitPaths(ctx context.Context, msg string, rels, rest []string) (string, error) {
	for _, rel := range append(append([]string{}, rels...), rest...) {
		if _, err := git(ctx, w.Dir, "", "--literal-pathspecs", "add", "-f", "-A", "--", rel); err != nil {
			return "", err
		}
	}
	if _, err := git(ctx, w.Dir, "", "diff", "--cached", "--quiet", "--no-ext-diff"); err == nil {
		return "", nil // nothing staged
	}
	if _, err := gitEnv(ctx, w.Dir, msg+"\n", w.commitEnv(), "commit", "-q", "-F", "-"); err != nil {
		return "", err
	}
	return git(ctx, w.Dir, "", "rev-parse", "HEAD")
}

// Head is the commit the worktree's branch points at.
func (w *Worktree) Head(ctx context.Context) (string, error) {
	return git(ctx, w.Dir, "", "rev-parse", "HEAD")
}

// AtStart is rel as the branch started, or nil when the branch's start has
// no such file.
func (w *Worktree) AtStart(ctx context.Context, rel string) ([]byte, error) {
	spec := "HEAD:" + filepath.ToSlash(rel)
	if _, err := git(ctx, w.Dir, "", "cat-file", "-e", spec); err != nil {
		return nil, nil
	}
	out, err := gitRaw(ctx, w.Dir, "", "cat-file", "blob", spec)
	return []byte(out), err
}

// Restore puts one staged file back the way it was when the stage was
// made, undoing whatever was written to it: its original content, or gone
// if the stage created it.
func (w *Worktree) Restore(ctx context.Context, rel string) error {
	at := filepath.Join(w.Dir, rel)
	if _, err := git(ctx, w.Dir, "", "cat-file", "-e", "HEAD:"+filepath.ToSlash(rel)); err != nil {
		// Not in the branch's start: the stage created it, and only inside
		// the worktree's own directories.
		if linked, err := w.pastLink(rel); linked || err != nil {
			return err
		}
		if err := os.Remove(at); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	// Plumbing: no hook in the work tree runs for it.
	_, err := gitEnv(ctx, w.Dir, "", configEnv([2]string{"core.hooksPath", os.DevNull}), "--literal-pathspecs", "checkout", "-q", "HEAD", "--", rel)
	return err
}

// pastLink reports whether a directory between the worktree and rel is a
// symlink.
func (w *Worktree) pastLink(rel string) (bool, error) {
	dir := filepath.Dir(filepath.Clean(rel))
	if dir == "." {
		return false, nil
	}
	p := w.Dir
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
}

// Remove deletes the worktree, and the branch too unless keepBranch.
func (w *Worktree) Remove(ctx context.Context, keepBranch bool) error {
	_, err := w.dirs.git(ctx, w.Repo, "worktree", "remove", "--force", w.Dir)
	if !keepBranch {
		_, berr := w.dirs.git(ctx, w.Repo, "branch", "-q", "-D", w.Branch)
		err = errors.Join(err, berr)
	}
	return err
}
