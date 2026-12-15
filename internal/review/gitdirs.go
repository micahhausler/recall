package review

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// GitDir is a checkout whose git directory is apart from its work tree,
// such as a dotfiles repo at ~ (review.repos).
type GitDir struct {
	WorkTree, Dir string
}

// GitDirs are the owner's separate git directories; nil means none. git
// can't find one from its work tree, so each command run at a listed work
// tree is told both. A linked worktree finds its own git directory and is
// never told.
type GitDirs []GitDir

// NewGitDirs resolves each path, so lookups compare real paths.
func NewGitDirs(dirs ...GitDir) GitDirs {
	var g GitDirs
	for _, d := range dirs {
		g = append(g, GitDir{WorkTree: Resolve(d.WorkTree), Dir: Resolve(d.Dir)})
	}
	return g
}

// GitDir is the git directory listed for the work tree at root, or "".
func (g GitDirs) GitDir(root string) string {
	if len(g) == 0 {
		return ""
	}
	root = Resolve(root)
	for _, d := range g {
		if SameDir(d.WorkTree, root) {
			return d.Dir
		}
	}
	return ""
}

// env tells git where root's repository is, when root is a listed work tree.
func (g GitDirs) env(root string) []string {
	if dir := g.GitDir(root); dir != "" {
		return []string{"GIT_DIR=" + dir, "GIT_WORK_TREE=" + Resolve(root)}
	}
	return nil
}

func (g GitDirs) git(ctx context.Context, root string, args ...string) (string, error) {
	out, err := g.gitRaw(ctx, root, args...)
	return strings.TrimSpace(out), err
}

func (g GitDirs) gitRaw(ctx context.Context, root string, args ...string) (string, error) {
	return gitEnv(ctx, root, "", g.env(root), args...)
}

func (g GitDirs) exists(ctx context.Context, root, ref string) bool {
	_, err := g.git(ctx, root, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// SameDir reports whether a and b are one directory, however each is
// spelled: macOS ignores case and Unicode form in a path.
func SameDir(a, b string) bool {
	if a == b {
		return true
	}
	sa, aerr := os.Stat(a)
	sb, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(sa, sb)
}

// Check returns git's own error when it can't read the checkout at root.
func (g GitDirs) Check(ctx context.Context, root string) error {
	top, err := g.git(ctx, root, "rev-parse", "--show-toplevel")
	if err == nil && !SameDir(top, root) {
		err = fmt.Errorf("%s isn't the top of a git checkout", root)
	}
	return err
}

// RepoRoot returns the top of the git checkout that holds path, which need
// not exist yet. ok is false when no checkout holds it. The nearest root
// wins, listed or not, as git itself would choose. A listed work tree git
// can't read is no checkout, never the repository around it, and neither
// is the listed tree around a repository git can't read.
func (g GitDirs) RepoRoot(ctx context.Context, path string) (root string, ok bool) {
	path = Resolve(path)
	dir := path
	for {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
	if top, err := git(ctx, dir, "", "rev-parse", "--show-toplevel"); err == nil && top != "" {
		root = Resolve(top)
	}
	if len(g) == 0 {
		return root, root != ""
	}
	unreadable := false
	for d := path; ; d = filepath.Dir(d) {
		if g.GitDir(d) != "" {
			if unreadable || g.Check(ctx, d) != nil {
				return "", false
			}
			return d, true
		}
		if root != "" && SameDir(d, root) {
			return root, true
		}
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil || errors.Is(err, fs.ErrPermission) {
			unreadable = true
		}
		if filepath.Dir(d) == d {
			return root, root != ""
		}
	}
}

// IgnoredLive reports whether an ignore rule matches path in the checkout
// that holds it and the index doesn't already track it. A path outside any
// checkout is not ignored, and the path need not exist yet.
func (g GitDirs) IgnoredLive(ctx context.Context, path string) bool {
	root, ok := g.RepoRoot(ctx, path)
	if !ok {
		return false
	}
	rel, err := filepath.Rel(root, Resolve(path))
	if err != nil {
		return false
	}
	_, gerr := g.git(ctx, root, "check-ignore", "-q", "--", rel)
	return gerr == nil
}

// Tracked lists the files git tracks in the checkout at root, relative to
// it, in the platform's separator.
func (g GitDirs) Tracked(ctx context.Context, root string) ([]string, error) {
	return g.list(ctx, root, "ls-files", "-z")
}

// list runs a git command that prints paths ended by NULs.
func (g GitDirs) list(ctx context.Context, root string, args ...string) ([]string, error) {
	out, err := g.gitRaw(ctx, root, args...)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, rel := range strings.Split(out, "\x00") {
		if rel != "" {
			files = append(files, filepath.FromSlash(rel))
		}
	}
	return files, nil
}

// UntrackedLive reports whether path exists in a checkout whose index
// doesn't hold it. A worktree starts without such a file, so an edit to it
// would commit it as a new one.
func (g GitDirs) UntrackedLive(ctx context.Context, path string) bool {
	path = Resolve(path)
	if _, err := os.Lstat(path); err != nil {
		return false
	}
	root, ok := g.RepoRoot(ctx, path)
	if !ok {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	_, gerr := g.git(ctx, root, "--literal-pathspecs", "ls-files", "--error-unmatch", "--", rel)
	return gerr != nil
}

// Unrelated reports whether the repository tracks files and the work tree
// at root has none of them. A clone with no index yet counts HEAD's.
func (g GitDirs) Unrelated(ctx context.Context, root string) bool {
	files, err := g.Tracked(ctx, root)
	if err == nil && len(files) == 0 {
		files, err = g.list(ctx, root, "ls-tree", "-r", "-z", "--name-only", "HEAD")
	}
	if err != nil {
		return false
	}
	for _, rel := range files {
		if _, err := os.Lstat(filepath.Join(root, rel)); err == nil {
			return false
		}
	}
	return len(files) > 0
}

// FoundGitDir is the git directory git finds from dir with no help, or "".
func FoundGitDir(ctx context.Context, dir string) string {
	found, err := git(ctx, dir, "", "rev-parse", "--absolute-git-dir")
	if err != nil {
		return ""
	}
	return Resolve(found)
}

// SharedConfig is key, read as typ (bool, path), in the config file every
// worktree of the git directory at dir shares; "" when unset.
func SharedConfig(ctx context.Context, dir, typ, key string) string {
	out, err := git(ctx, dir, "", "config", "--file", filepath.Join(dir, "config"), "--type="+typ, "--get", key)
	if err != nil {
		return ""
	}
	return out
}
