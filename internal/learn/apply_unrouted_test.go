package learn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// learn.check and git's hooks run the repo's own files: a changed file no
// proposal was routed to is put back first.
func TestUnroutedFilesArePutBackBeforeTheCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		file  string
		setup func(t *testing.T, f *applyFixture)
	}{
		"learn.check": {"check.sh", func(t *testing.T, f *applyFixture) {
			f.applier.Check = "sh ./check.sh"
		}},
		"a pre-commit hook": {".githooks/pre-commit", func(t *testing.T, f *applyFixture) {
			gitIn(t, f.dot, "config", "core.hooksPath", ".githooks")
		}},
		"a post-checkout hook": {".githooks/post-checkout", func(t *testing.T, f *applyFixture) {
			gitIn(t, f.dot, "config", "core.hooksPath", ".githooks")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newApplyFixture(t, branchFirst)
			// The repo's own files, tracked and pushed.
			writeFile(t, filepath.Join(f.dot, tc.file), "#!/bin/sh\nexit 0\n")
			writeFile(t, filepath.Join(f.dot, ".aaa.md"), "notes\n")
			if err := os.Chmod(filepath.Join(f.dot, tc.file), 0o755); err != nil {
				t.Fatal(err)
			}
			gitIn(t, f.dot, "add", "-A")
			gitIn(t, f.dot, "commit", "-q", "-m", "tooling")
			gitIn(t, f.dot, "push", "-q", "origin", "HEAD:main")
			tc.setup(t, f)
			marker := filepath.Join(f.home, "ran")
			f.editor.Apply = func(input string, dirs []string) (string, error) {
				var out []string
				for _, line := range strings.Split(input, "\n") {
					if p, ok := strings.CutPrefix(line, "- edit: "); ok {
						writeFile(t, p, "# Rules\n\n- one\n- Branch before committing.\n")
						out = append(out, "Applied[add]: Branch first -- "+p)
					}
				}
				// Not routed.
				writeFile(t, filepath.Join(dirs[0], tc.file), "#!/bin/sh\ntouch '"+marker+"'\nexit 0\n")
				writeFile(t, filepath.Join(dirs[0], ".aaa.md"), "more notes\n")
				return strings.Join(out, "\n"), nil
			}
			plan, err := f.applier.Plan(ctx, f.run)
			if err != nil {
				t.Fatal(err)
			}
			res, err := f.applier.Run(ctx, plan)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Changes) != 1 {
				t.Fatalf("changes = %+v", res.Changes)
			}
			if got := gitIn(t, f.dot, "show", "--name-only", "--format=", plan.Branch); got != ".claude/CLAUDE.md" {
				t.Errorf("the commit holds %q, want the routed file alone", got)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Errorf("%s ran as the model left it", tc.file)
			}
		})
	}
}
