package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A directory whose name only begins with .claude keeps its paths.
func TestShadowLeavesClaudePrefixedNamesAlone(t *testing.T) {
	wt := filepath.Join(t.TempDir(), "wt")
	run := t.TempDir()
	input := "- edit: " + filepath.Join(wt, ".claude", "CLAUDE.md") + "\n"
	writeFile(t, filepath.Join(wt, ".claude", "CLAUDE.md"), "- old\n")
	var others []string
	for _, dir := range []string{".claude-plugin", ".claude.d", ".claude~", ".claude+old", ".claude@2", ".claude=x", ".claude%", ".claude#1", ".claudeé"} {
		p := filepath.Join(wt, dir, "notes.md")
		writeFile(t, p, "- old\n")
		others = append(others, p)
		input += "- edit: " + p + "\n"
	}
	got, _, shadows, err := shadowClaudeDirs(input, run, []string{wt})
	if err != nil {
		t.Fatal(err)
	}
	if len(shadows) != 1 {
		t.Errorf("shadows = %+v, want only .claude", shadows)
	}
	for _, p := range others {
		if !strings.Contains(got, "- edit: "+p+"\n") {
			t.Errorf("%s was rewritten:\n%s", p, got)
		}
	}
	for _, line := range strings.Split(got, "\n") {
		if p, ok := strings.CutPrefix(line, "- edit: "); ok {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("the input names %s, which doesn't exist", p)
			}
		}
	}
}
