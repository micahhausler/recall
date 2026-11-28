package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func warningFor(t *testing.T, c *Config, key string) Warning {
	t.Helper()
	for _, w := range c.Warnings() {
		if w.Key == key {
			return w
		}
	}
	t.Fatalf("no warning for %q in %v", key, c.Warnings())
	return Warning{}
}

func TestWarningRemoved(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	writeConfig(t, base, "[learn]\nledger = \"~/x\"\nnewer_key = 1\n\n[newer]\n")
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningFor(t, c, "learn.ledger"); !w.Removed() || w.Table() {
		t.Errorf("learn.ledger: removed = %v, table = %v", w.Removed(), w.Table())
	}
	if w := warningFor(t, c, "learn.newer_key"); w.Removed() {
		t.Error("learn.newer_key reads as removed")
	}
	if w := warningFor(t, c, "newer"); !w.Table() {
		t.Error("[newer] isn't a table warning")
	}
}

// Deleting a key's line leaves every other byte of an owner's file alone.
func TestRemoveKeyOwnerFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	body := "# mine\r\nhost = \"laptop-a\"\n\n[learn]\n# a comment\nledger = \"~/x\"  # old\nnewer_key = 1\nrunner = \"claude\"\n"
	writeConfig(t, base, body)
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	w := warningFor(t, c, "learn.ledger")
	if err := RemoveKey(w); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(base)
	want := strings.Replace(body, "ledger = \"~/x\"  # old\n", "", 1)
	if string(got) != want {
		t.Errorf("file =\n%q\nwant\n%q", got, want)
	}
}

func TestRemoveKeyEmptyTableAndDotted(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	body := "newer.a = 1\nhost = \"laptop-a\"\n[gone]\n"
	writeConfig(t, base, body)
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"newer.a", "gone"} {
		if err := RemoveKey(warningFor(t, c, key)); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if c, err = Load(base); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(base)
	if string(got) != "host = \"laptop-a\"\n" {
		t.Errorf("file = %q", got)
	}
	if len(c.Warnings()) != 0 {
		t.Errorf("warnings left: %v", c.Warnings())
	}
}

// A value over several lines, or one inside an inline table, is the
// owner's to delete.
func TestRemoveKeyByHand(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	body := "newer_list = [\n  \"a\",\n  \"b\",\n]\nnewer_text = \"\"\"\nx = 1\n\"\"\"\nnewer_inline = { a = 1, b = 2 }\n"
	writeConfig(t, base, body)
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"newer_list", "newer_text", "newer_inline.a"} {
		if err := RemoveKey(warningFor(t, c, key)); !errors.Is(err, ErrByHand) {
			t.Errorf("%s: err = %v, want ErrByHand", key, err)
		}
	}
	if got, _ := os.ReadFile(base); string(got) != body {
		t.Errorf("file changed:\n%s", got)
	}
}

// recall's own drop-in is rewritten the way config set writes it.
func TestRemoveKeySetFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	set := filepath.Join(dir, "config.d", SetFile)
	writeConfig(t, set, setHeader+"host = 'laptop-a'\n\n[learn]\nledger = '~/x'\n")
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveKey(warningFor(t, c, "learn.ledger")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(set)
	if !strings.HasPrefix(string(got), setHeader) || strings.Contains(string(got), "ledger") || strings.Contains(string(got), "[learn]") || !strings.Contains(string(got), "laptop-a") {
		t.Errorf("set file =\n%s", got)
	}
	if c, err = Load(base); err != nil || len(c.Warnings()) != 0 {
		t.Errorf("reload: %v, %v", err, c.Warnings())
	}
}

func TestEncryptErrorCarriesOrigin(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	writeConfig(t, base, "host = \"laptop-a\"\n[store.encrypt]\nrecipient = \"x\"\n")
	_, err := Load(base)
	var e *RemovedEncryptError
	if !errors.As(err, &e) {
		t.Fatalf("err = %v, want a RemovedEncryptError", err)
	}
	if e.Key != "store.encrypt.recipient" || e.Origin.File != base || e.Origin.Line != 3 {
		t.Errorf("error = %+v", e)
	}
	if !strings.Contains(err.Error(), "client-side encryption") {
		t.Errorf("message = %s", err)
	}
}

func TestRemovableKeyWritesNothing(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	body := "newer = 1\nlist = [\n  1,\n]\n"
	writeConfig(t, base, body)
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemovableKey(warningFor(t, c, "newer")); err != nil {
		t.Errorf("newer: %v", err)
	}
	if err := RemovableKey(warningFor(t, c, "list")); !errors.Is(err, ErrByHand) {
		t.Errorf("list: %v", err)
	}
	if got, _ := os.ReadFile(base); string(got) != body {
		t.Errorf("file changed: %s", got)
	}
}

// A symlinked config stays a link; its target loses the key.
func TestRemoveKeyThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "recall.toml")
	writeConfig(t, target, "host = \"laptop-a\"\nnewer = 1\n")
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "config.toml")
	if err := os.Symlink(target, base); err != nil {
		t.Fatal(err)
	}
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveKey(warningFor(t, c, "newer")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(base); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("config.toml is no longer a link: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "host = \"laptop-a\"\n" {
		t.Errorf("target = %q", got)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o600 {
		t.Errorf("target mode = %v", fi.Mode().Perm())
	}
}

// A table header with comments under it stays: deleting it would leave
// them under the table before.
func TestRemoveTableWithCommentsIsByHand(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.toml")
	body := "host = \"laptop-a\"\n[gone]\n# what gone was for\n"
	writeConfig(t, base, body)
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveKey(warningFor(t, c, "gone")); !errors.Is(err, ErrByHand) || !strings.Contains(err.Error(), "comment") {
		t.Errorf("err = %v, want ErrByHand naming the comments", err)
	}
	if got, _ := os.ReadFile(base); string(got) != body {
		t.Errorf("file changed: %q", got)
	}
}
