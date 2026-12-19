package harness

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A source directory that is a link to another directory is read like any
// other, under its own name; a link inside it is still skipped.
func TestWalkFilesFollowsALinkedRoot(t *testing.T) {
	dir := t.TempDir()
	elsewhere := filepath.Join(dir, "disk", "sessions")
	for _, d := range []string{filepath.Join(elsewhere, "p"), filepath.Join(dir, "other"), filepath.Join(dir, "agent")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(elsewhere, "p", "s.jsonl"), filepath.Join(dir, "other", "o.jsonl")} {
		if err := os.WriteFile(f, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(dir, "agent", "projects")
	if err := os.Symlink(elsewhere, root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "other"), filepath.Join(elsewhere, "linked")); err != nil {
		t.Fatal(err)
	}
	files, err := WalkFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Rel != "projects/p/s.jsonl" {
		t.Fatalf("files = %+v, want only projects/p/s.jsonl", files)
	}
	sessions, err := SessionsUnder(root, filepath.Dir(root), func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Path != filepath.Join(root, "p", "s.jsonl") {
		t.Errorf("sessions = %+v, want the transcript under the linked root", sessions)
	}
	week, err := WeekFiles(root, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(week) != 1 || week[0] != "projects/p/s.jsonl" {
		t.Errorf("week files = %v, want projects/p/s.jsonl", week)
	}
}

// A root written with a trailing slash, a link or not, lists its files as
// paths that filepath.Dir(root) reaches, as every caller joins them.
func TestWalkFilesWithATrailingSlash(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "agent", "projects")
	if err := os.MkdirAll(filepath.Join(projects, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projects, "p", "s.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "linked")
	if err := os.Symlink(projects, linked); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{projects + "/", linked + "/"} {
		sessions, err := SessionsUnder(root, filepath.Dir(root), func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		if len(sessions) != 1 {
			t.Fatalf("%s: sessions = %+v, want one", root, sessions)
		}
		if _, err := os.Stat(sessions[0].Path); err != nil {
			t.Errorf("%s: the session's path names no file: %v", root, err)
		}
		week, err := WeekFiles(root, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(week) != 1 {
			t.Fatalf("%s: week files = %v, want one", root, week)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(root), filepath.FromSlash(week[0]))); err != nil {
			t.Errorf("%s: the week's file names no file under the root's parent: %v", root, err)
		}
	}
}
