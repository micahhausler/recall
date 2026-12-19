package lint

import (
	"os"
	"path/filepath"
	"testing"
)

// A link written with URL escapes names the file it decodes to.
func TestLinkWithURLEscapes(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "AGENTS.md")
	for p, s := range map[string]string{
		root:                                "See [notes](team%20notes.md), [raw](100%25.md), and [gone](no%20such.md).\n",
		filepath.Join(dir, "team notes.md"): "# notes\n",
		filepath.Join(dir, "100%.md"):       "# percent\n",
	} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &Linter{Home: dir}
	got, err := l.Run([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Message != "link no%20such.md: "+filepath.Join(dir, "no%20such.md")+" doesn't exist" {
		t.Errorf("findings = %v, want only the link to the file that is gone", got)
	}
	if reach := l.Reach([]string{root}); len(reach) != 3 {
		t.Errorf("Reach = %v, want the file and both it links to", reach)
	}
}
