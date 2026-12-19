package learn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a git hook writes when the worktree is added is neither put back
// nor committed, so learn.check still finds it. A file the model wrote
// over one of those, or anywhere else off its routes, is put back.
func TestApplyLeavesHookWrittenFilesAlone(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, branchFirst)
	writeFile(t, filepath.Join(f.dot, ".gitignore"), "deps/\n")
	gitIn(t, f.dot, "add", "-A")
	gitIn(t, f.dot, "commit", "-q", "-m", "ignore deps")
	gitIn(t, f.dot, "push", "-q", "origin", "HEAD:main")
	hooks := filepath.Join(f.home, "hooks")
	writeFile(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\n[ \"$3\" = 1 ] || exit 0\n"+
		"mkdir -p deps && echo tool > deps/tool.txt && echo made > generated.txt && echo made > rewritten.txt\n"+
		// A repository of its own, which git reports as one directory.
		"(unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX; git init -q vendor/tool) && echo x > vendor/tool/x.txt\n")
	if err := os.Chmod(filepath.Join(hooks, "post-checkout"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.dot, "config", "core.hooksPath", hooks)
	f.applier.Check = "test -f deps/tool.txt && test -f generated.txt && test -f vendor/tool/x.txt && test ! -e rewritten.txt && test ! -e stray.txt"
	var out strings.Builder
	f.applier.Out = &out
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		writeFile(t, filepath.Join(dirs[0], "stray.txt"), "left behind\n")
		writeFile(t, filepath.Join(dirs[0], "rewritten.txt"), "the model's own text\n")
		var lines []string
		for _, line := range strings.Split(input, "\n") {
			if p, ok := strings.CutPrefix(line, "- edit: "); ok {
				writeFile(t, p, "# Rules\n\n- one\n- Branch before committing.\n")
				lines = append(lines, "Applied[add]: Branch first -- "+p)
			}
		}
		return strings.Join(lines, "\n"), nil
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	if len(res.Changes) != 1 || res.Changes[0].Error != "" {
		t.Fatalf("changes = %+v", res.Changes)
	}
	if got := strings.TrimSpace(gitIn(t, f.dot, "show", "--name-only", "--format=", plan.Branch)); got != ".claude/CLAUDE.md" {
		t.Errorf("the commit holds %q, want .claude/CLAUDE.md alone", got)
	}
	for _, name := range []string{"stray.txt", "rewritten.txt"} {
		if !strings.Contains(out.String(), name) {
			t.Errorf("%s wasn't put back:\n%s", name, out.String())
		}
	}
	for _, name := range []string{"generated.txt", "deps/tool.txt", "vendor/tool"} {
		if strings.Contains(out.String(), name) {
			t.Errorf("%s, which a git hook wrote, was put back:\n%s", name, out.String())
		}
	}
}
