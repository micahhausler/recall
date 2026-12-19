package recur

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CronTZIgnored says why the cron installed under root would ignore
// CRON_TZ=tz, or "" when tz is unset, matches the system timezone, or
// that cron reads it. Debian's and Ubuntu's cron, the Vixie fork, runs
// every job in the system timezone; cronie reads CRON_TZ.
func CronTZIgnored(tz, root string, now time.Time) string {
	if tz == "" || root == "" || !debianCron(root) {
		return ""
	}
	sys := systemZone(root)
	if sys != "" && sameZone(tz, sys, now) {
		return ""
	}
	in := "the system timezone"
	if sys != "" {
		in += ", " + sys
	}
	return fmt.Sprintf("recur.cron_tz = %q, and this machine's cron (Debian's cron package) ignores CRON_TZ, so jobs run in %s; leave recur.cron_tz unset and write each schedule in %s", tz, in, in)
}

// debianCron reports Debian's cron package installed under root, and not
// cronie.
func debianCron(root string) bool {
	info := filepath.Join(root, "var", "lib", "dpkg", "info")
	_, cron := os.Stat(filepath.Join(info, "cron.list"))
	_, cronie := os.Stat(filepath.Join(info, "cronie.list"))
	return cron == nil && cronie != nil
}

// systemZone names the system timezone under root, or "": the
// /etc/localtime link first, as /etc/timezone can be stale.
func systemZone(root string) string {
	if dest, err := os.Readlink(filepath.Join(root, "etc", "localtime")); err == nil {
		if _, name, ok := strings.Cut(dest, "zoneinfo/"); ok {
			return name
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "etc", "timezone")); err == nil {
		if name := strings.TrimSpace(string(data)); name != "" {
			return name
		}
	}
	return ""
}

// sameZone reports two zone names with the same offsets now and half a
// year on, so either reads a schedule the same.
func sameZone(a, b string, now time.Time) bool {
	if a == b {
		return true
	}
	la, errA := time.LoadLocation(a)
	lb, errB := time.LoadLocation(b)
	if errA != nil || errB != nil {
		return false
	}
	for _, t := range []time.Time{now, now.AddDate(0, 6, 0)} {
		_, oa := t.In(la).Zone()
		_, ob := t.In(lb).Zone()
		if oa != ob {
			return false
		}
	}
	return true
}
