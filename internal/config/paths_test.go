package config

import "testing"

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
