package learn

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/micahhausler/recall/internal/review"
)

// A root context file linked to a file outside the checkout isn't the
// repo's own.
func TestDiscoverRepoLeavesOutLinkOutOfCheckout(t *testing.T) {
	isolateGit(t)
	base := review.Resolve(t.TempDir())
	global := filepath.Join(base, "dotfiles", "base.md")
	writeFile(t, global, "- global\n")
	project := liveRepo(t, base, "project", map[string]string{"README.md": "x\n", "docs/AGENTS.md": "- local\n"})
	if err := os.Symlink(global, filepath.Join(project, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	// A link that stays inside the checkout still counts, once.
	if err := os.Symlink(filepath.Join("docs", "AGENTS.md"), filepath.Join(project, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, project, "add", "-A")
	gitIn(t, project, "commit", "-q", "-m", "links")
	repo, err := DiscoverRepo(context.Background(), nil, project, testLayout)
	if err != nil {
		t.Fatal(err)
	}
	if r := repoOf([]Repo{repo}, global); r != nil {
		t.Errorf("the file outside the checkout became the repo's own context file: %+v", repo.Files)
	}
	if r := repoOf([]Repo{repo}, filepath.Join(project, "docs", "AGENTS.md")); r == nil || len(repo.Files) != 1 {
		t.Errorf("files = %+v, want the one file the inside link names", repo.Files)
	}
}
