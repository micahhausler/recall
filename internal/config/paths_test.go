package config

import (
	"strings"
	"testing"
)

func TestTilde(t *testing.T) {
	for _, tc := range []struct{ path, home, want string }{
		{"/home/you", "/home/you", "~"},
		{"/home/you/.config/recall", "/home/you", "~/.config/recall"},
		{"/home/you/.config/recall", "/home/you/", "~/.config/recall"},
		{"/home/you", "/home/you/", "~"},
		{"/home/youth/notes", "/home/you", "/home/youth/notes"},
		{"/srv/notes", "/home/you", "/srv/notes"},
	} {
		if got := Tilde(tc.path, tc.home); got != tc.want {
			t.Errorf("Tilde(%q, %q) = %q, want %q", tc.path, tc.home, got, tc.want)
		}
	}
}

func TestStateDir(t *testing.T) {
	if got := StateDir("/home/you"); got != "/home/you/.local/state/recall" {
		t.Errorf("StateDir = %q", got)
	}
	if got := LedgerPath("/home/you"); got != "/home/you/.local/state/recall/ledger.json" {
		t.Errorf("LedgerPath = %q", got)
	}
}

// A variable after a leading ~/ or $HOME/ stays as written, so a public
// path that holds one, set or not, is refused.
func TestPublicPathsRefuseAVariableLeftAsWritten(t *testing.T) {
	t.Setenv("RECALL_TEST_SET", "pub")
	for _, tc := range []struct{ toml, want string }{
		{"[keep]\npublic = [\"~/src/$RECALL_TEST_SET\"]\n", "config.toml:2: keep.public \"~/src/$RECALL_TEST_SET\" holds $RECALL_TEST_SET"},
		{"[keep]\npublic = [\"$HOME/src/${RECALL_TEST_UNSET}\"]\n", "config.toml:2: keep.public \"$HOME/src/${RECALL_TEST_UNSET}\" holds $RECALL_TEST_UNSET"},
		{"[learn]\nrepo_notes = \"~/notes/$RECALL_TEST_SET\"\n", "config.toml:2: learn.repo_notes \"~/notes/$RECALL_TEST_SET\" holds $RECALL_TEST_SET"},
		{"[keep]\npublic = [\"~/src/pub$\", \"/srv/$RECALL_TEST_SET\"]\n", ""},
	} {
		b := base(t)
		write(t, b, tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Settings("/home/you", "laptop-a")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: err = %v, want %q", tc.toml, err, tc.want)
		}
	}
}
