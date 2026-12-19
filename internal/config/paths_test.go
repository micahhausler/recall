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
		{"[keep]\npublic = [\"/srv/$RECALL_TEST_SET\"]\n", "config.toml:2: keep.public \"/srv/$RECALL_TEST_SET\" reads $RECALL_TEST_SET"},
		{"[keep]\npublic = [\"~/src/pub$\", \"${HOME}/src\"]\n", ""},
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

// Every path key takes an absolute path or one under ~/ or $HOME/, and
// refuses a relative path, any other variable, and $HOME with no home.
func TestEveryPathKeyIsAbsoluteOrUnderHome(t *testing.T) {
	t.Setenv("RECALL_TEST_SET", "/srv")
	keys := map[string]func(v string) string{
		"store.path":             func(v string) string { return "[store]\npath = " + v + "\n" },
		"harness.claude.source":  func(v string) string { return "[harness.claude]\nsource = " + v + "\n" },
		"learn.targets":          func(v string) string { return "[learn]\ntargets = [" + v + "]\n" },
		"learn.repos":            func(v string) string { return "[learn]\nrepos = [" + v + "]\n" },
		"learn.repo_notes":       func(v string) string { return "[learn]\nrepo_notes = " + v + "\n" },
		"learn.skills":           func(v string) string { return "[learn]\nskills = " + v + "\n" },
		"learn.bin":              func(v string) string { return "[learn]\nbin = " + v + "\n" },
		"learn.settings":         func(v string) string { return "[learn]\nsettings = " + v + "\n" },
		"lint.ignore":            func(v string) string { return "[lint]\nignore = [" + v + "]\n" },
		"keep.bin":               func(v string) string { return "[keep]\nbin = " + v + "\n" },
		"keep.public":            func(v string) string { return "[keep]\npublic = [" + v + "]\n" },
		"review.repos.a.path":    func(v string) string { return "[review.repos.a]\npath = " + v + "\n" },
		"review.repos.a.git_dir": func(v string) string { return "[review.repos.a]\npath = \"/srv/a\"\ngit_dir = " + v + "\n" },
		"extensions.keep":        func(v string) string { return "[extensions]\nkeep = [" + v + "]\n" },
	}
	for key, doc := range keys {
		for _, tc := range []struct{ value, home, want string }{
			{`"rel/x"`, "/home/you", "isn't an absolute path or one under ~"},
			{`"$RECALL_TEST_SET/x"`, "/home/you", "reads $RECALL_TEST_SET"},
			{`"${RECALL_TEST_UNSET}/x"`, "/home/you", "reads $RECALL_TEST_UNSET"},
			{`"~/x/$RECALL_TEST_SET"`, "/home/you", "holds $RECALL_TEST_SET"},
			{`"$HOME/x"`, "", "reads $HOME, which has no value here"},
			{`"~/x"`, "", "reads $HOME, which has no value here"},
			{`"/srv/x"`, "/home/you", ""},
			{`"~/x"`, "/home/you", ""},
			{`"$HOME/x"`, "/home/you", ""},
		} {
			b := base(t)
			write(t, b, doc(tc.value))
			c, err := Load(b)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Settings(tc.home, "laptop-a")
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("%s = %s: %v", key, tc.value, err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), "config.toml:") || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("%s = %s with home %q: err = %v, want the file, the key, and %q", key, tc.value, tc.home, err, tc.want)
			}
		}
	}
}
