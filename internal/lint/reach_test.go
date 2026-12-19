package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A line past bufio.Scanner's default limit doesn't empty Reach or fail Run.
func TestReachLongLine(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "AGENTS.md")
	linked := filepath.Join(dir, "notes.md")
	other := filepath.Join(dir, "other.md")
	long := "![chart](data:image/png;base64," + strings.Repeat("A", 70<<10) + ")\n"
	for p, s := range map[string]string{
		root:   "# rules\n\nSee [notes](notes.md).\n",
		linked: "# notes\n" + long + "- a rule\n[other](other.md)\n",
		other:  "# other\n",
	} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &Linter{Home: dir}
	if got := l.Reach([]string{root}); len(got) != 3 {
		t.Errorf("Reach = %v, want all three files", got)
	}
	if _, err := l.Run([]string{root}); err != nil {
		t.Errorf("Run: %v", err)
	}
}

// An @import that names a directory doesn't empty Reach or fail Run.
func TestReachImportDirectory(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "CLAUDE.md")
	if err := os.Mkdir(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, []byte("# rules\n@docs\n- a rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Linter{Home: dir}
	if got := l.Reach([]string{root}); len(got) != 1 || got[0] != root {
		t.Errorf("Reach = %v, want only %s", got, root)
	}
	if _, err := l.Run([]string{root}); err != nil {
		t.Errorf("Run: %v", err)
	}
}

// Reach keeps what it read when a later file can't be read through, and
// Run names that file.
func TestReachKeepsFilesBeforeAReadError(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "AGENTS.md")
	huge := filepath.Join(dir, "huge.md")
	if err := os.WriteFile(root, []byte("# rules\n[huge](huge.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(huge, []byte(strings.Repeat("x", maxLine+1)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Linter{Home: dir}
	if got := l.Reach([]string{root}); len(got) != 2 {
		t.Errorf("Reach = %v, want both files", got)
	}
	if _, err := l.Run([]string{root}); err == nil || !strings.Contains(err.Error(), huge) {
		t.Errorf("Run error = %v, want it to name %s", err, huge)
	}
}
