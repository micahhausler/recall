package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStablePath(t *testing.T) {
	dir := t.TempDir()
	cellar := filepath.Join(dir, "Caskroom", "recall", "0.6.0")
	bin := filepath.Join(dir, "bin")
	other := filepath.Join(dir, "other")
	for _, d := range []string{cellar, bin, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(cellar, "recall")
	if err := os.WriteFile(exe, []byte("a"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "recall")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(other, "recall")
	if err := os.WriteFile(unrelated, []byte("b"), 0o755); err != nil {
		t.Fatal(err)
	}
	found := func(p string) func(string) (string, error) {
		return func(string) (string, error) { return p, nil }
	}
	missing := func(string) (string, error) { return "", errors.New("not found") }

	for name, tc := range map[string]struct {
		look func(string) (string, error)
		want string
	}{
		"link to exe":         {found(link), link},
		"exe itself":          {found(exe), exe},
		"another binary":      {found(unrelated), exe},
		"not on PATH":         {missing, exe},
		"PATH entry vanished": {found(filepath.Join(bin, "gone")), exe},
	} {
		if got := stablePath(exe, tc.look); got != tc.want {
			t.Errorf("%s: stablePath = %q, want %q", name, got, tc.want)
		}
	}
}
