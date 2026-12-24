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

// Antigravity @[label](path) includes are followed by Reach and checked by Run
// without being misparsed as bare @path imports.
func TestReachFollowsAtLabelIncludes(t *testing.T) {
	home := t.TempDir()
	sharedDir := filepath.Join(home, ".agents")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(sharedDir, "shared.md")
	nested := filepath.Join(home, "nested.md")
	root := filepath.Join(home, "GEMINI.md")
	for p, s := range map[string]string{
		root:   "# rules\n@[shared](~/.agents/shared.md)\n@[rel](./nested.md)\n",
		shared: "# shared\n",
		nested: "# nested\n",
	} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &Linter{Home: home}
	if got := l.Reach([]string{root}); len(got) != 3 {
		t.Errorf("Reach = %v, want all three files", got)
	}
	if findings, err := l.Run([]string{root}); err != nil || len(findings) != 0 {
		t.Errorf("Run = %v, %v; want zero findings", findings, err)
	}

	// A missing @[label](path) reports a finding unless ignored.
	missing := filepath.Join(home, "nope.md")
	if err := os.WriteFile(root, []byte("@[missing](./nope.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := l.Run([]string{root})
	if err != nil || len(findings) != 1 || !strings.Contains(findings[0].Message, "include ./nope.md") {
		t.Errorf("missing include: findings=%v err=%v", findings, err)
	}
	l.Ignore = map[string]bool{missing: true}
	if findings, err := l.Run([]string{root}); err != nil || len(findings) != 0 {
		t.Errorf("ignored include: findings=%v err=%v", findings, err)
	}
}
