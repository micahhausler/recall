package recur

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeRoot(t *testing.T, pkgs []string, zone string) string {
	t.Helper()
	root := t.TempDir()
	info := filepath.Join(root, "var", "lib", "dpkg", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		if err := os.WriteFile(filepath.Join(info, p+".list"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if zone != "" {
		if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/usr/share/zoneinfo/"+zone, filepath.Join(root, "etc", "localtime")); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// Debian's cron ignores CRON_TZ, so a cron_tz other than the system zone
// warns; cronie, a matching zone, or no cron_tz doesn't.
func TestCronTZIgnored(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		tz, zone string
		pkgs     []string
		warn     bool
	}{
		"debian, other zone": {"America/Los_Angeles", "Etc/UTC", []string{"cron"}, true},
		"debian, no zone":    {"America/Los_Angeles", "", []string{"cron"}, true},
		"debian, same zone":  {"America/Los_Angeles", "America/Los_Angeles", []string{"cron"}, false},
		"debian, alias zone": {"US/Pacific", "America/Los_Angeles", []string{"cron"}, false},
		"cronie":             {"America/Los_Angeles", "Etc/UTC", []string{"cronie"}, false},
		"both":               {"America/Los_Angeles", "Etc/UTC", []string{"cron", "cronie"}, false},
		"no dpkg cron":       {"America/Los_Angeles", "Etc/UTC", nil, false},
		"unset":              {"", "Etc/UTC", []string{"cron"}, false},
	} {
		got := CronTZIgnored(tc.tz, fakeRoot(t, tc.pkgs, tc.zone), now)
		if (got != "") != tc.warn {
			t.Errorf("%s: %q, want a warning: %v", name, got, tc.warn)
		}
		if tc.warn && !strings.Contains(got, "leave recur.cron_tz unset") {
			t.Errorf("%s: %q doesn't say to leave cron_tz unset", name, got)
		}
	}
	// A stale /etc/timezone loses to the link.
	root := fakeRoot(t, []string{"cron"}, "America/Los_Angeles")
	if err := os.WriteFile(filepath.Join(root, "etc", "timezone"), []byte("Etc/UTC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := CronTZIgnored("America/Los_Angeles", root, now); got != "" {
		t.Errorf("stale /etc/timezone: %q", got)
	}
	if got := CronTZIgnored("America/Los_Angeles", "", now); got != "" {
		t.Errorf("no root: %q", got)
	}
}
