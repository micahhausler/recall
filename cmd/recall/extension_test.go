package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtensionPrintsOnlyItsOwnFiles(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.md")
	recur := filepath.Join(dir, "recur.md")
	if err := os.WriteFile(keep, []byte("from keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recur, []byte("from recur\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tempHome(t, "[extensions]\nkeep = [\""+keep+"\"]\nrecur = [\""+recur+"\"]\n")

	code, out, errOut := capture(t, "extension", "keep")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := "from keep\n"; out != want {
		t.Errorf("keep: got %q, want %q", out, want)
	}
}

func TestExtensionArchiveChatsIsIgnored(t *testing.T) {
	old := filepath.Join(t.TempDir(), "archive-chats.md")
	if err := os.WriteFile(old, []byte("from archive-chats\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tempHome(t, "[extensions]\narchive-chats = [\""+old+"\"]\n")

	for _, name := range []string{"archive", "archive-chats"} {
		code, out, errOut := capture(t, "extension", name)
		if code != 0 {
			t.Fatalf("%s: exit %d, stderr %q", name, code, errOut)
		}
		if out != "" {
			t.Errorf("%s: got %q, want nothing", name, out)
		}
	}
}
