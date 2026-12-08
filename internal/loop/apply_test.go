package loop

import "testing"

func TestLearnBranch(t *testing.T) {
	for _, tc := range []struct{ host, day, want string }{
		{"laptop-a", "2026-11-19", "learn-laptop-a-2026-11-19"},
		{"laptop-a", "2026-11-19-2", "learn-laptop-a-2026-11-19-2"},
		{"Laptop A.local", "2026-11-19", "learn-Laptop-A-local-2026-11-19"},
		{"", "2026-11-19", "learn-2026-11-19"},
	} {
		if got := learnBranch(tc.host, tc.day); got != tc.want {
			t.Errorf("learnBranch(%q, %q) = %q, want %q", tc.host, tc.day, got, tc.want)
		}
	}
}
