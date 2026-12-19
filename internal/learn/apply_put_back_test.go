package learn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file the binary can't put back holds its own repo's change back, as a
// failed check does. The other repos' changes are published, and the run
// is recorded.
func TestApplyHoldsBackTheRepoItCannotPutBack(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, mixedProposals)
	edit := fakeApply("edited")
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		for _, dir := range dirs {
			if filepath.Base(dir) != "kit" {
				continue
			}
			// git reports a repository of its own as one directory.
			nested := filepath.Join(dir, "nested")
			if err := os.MkdirAll(nested, 0o755); err != nil {
				return "", err
			}
			gitIn(t, nested, "init", "-q")
			writeFile(t, filepath.Join(nested, "notes.md"), "notes\n")
		}
		return edit(input, dirs)
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	if err == nil || !strings.Contains(err.Error(), "change not published for "+f.kit) {
		t.Fatalf("run err = %v, want kit's change not published", err)
	}
	if res == nil || len(res.Changes) != 2 {
		t.Fatalf("result = %+v", res)
	}
	for _, c := range res.Changes {
		switch c.Repo {
		case f.kit:
			if !strings.Contains(c.Error, "putting back nested/") || !strings.Contains(c.Error, "staged in") || c.Where != "" {
				t.Errorf("kit: %+v, want it held back for nested/", c)
			}
		case f.dot:
			if c.Error != "" || c.Where == "" {
				t.Errorf("dotfiles: %+v, want it published", c)
			}
		}
	}
	if len(f.pub.Changes) != 1 {
		t.Errorf("published %d changes, want dotfiles' alone", len(f.pub.Changes))
	}
	// The run is on record, so a retry stops there, not on a branch.
	if _, err := f.applier.Plan(ctx, f.run); !errors.Is(err, ErrApplied) {
		t.Errorf("planning the same run again: %v, want %v", err, ErrApplied)
	}
}
