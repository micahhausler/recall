package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/recur"
)

// One job's bad schedule doesn't stop the scheduler from running another.
func TestRecurRunSurvivesAnotherJobsSchedule(t *testing.T) {
	fakeStatusCrontab(t)
	home := tempHome(t, `[recur.jobs.recall-sync]
schedule = "0 12 * * 1"
command = "echo ran"

[recur.jobs.backup]
schedule = "0 25 * * *"
command = "echo backup"
`)
	rc, err := recurMain("run", []string{"run", "recall-sync"}, false, "cron", "/x/bin/recall")
	if err != nil || rc != 0 {
		t.Errorf("recur run recall-sync = %d, %v; want it to run", rc, err)
	}
	data, _ := os.ReadFile(filepath.Join(recur.StateDir(home), "recall-sync.log"))
	if !strings.Contains(string(data), "ran") {
		t.Errorf("job log = %q, want the job's output", data)
	}
	// check still refuses the bad schedule.
	if rc, err := recurMain("check", []string{"check"}, false, "cron", "/x/bin/recall"); err == nil || rc != 2 {
		t.Errorf("recur check = %d, %v; want the bad schedule refused", rc, err)
	}
}

// A run reads recur.env and its own job. A path variable recur.env sets
// has no value where the scheduler starts the run, and the job still runs.
func TestRecurRunLeavesOtherKeysToTheJob(t *testing.T) {
	fakeStatusCrontab(t)
	t.Setenv("RECALL_TEST_PUB", "")
	home := tempHome(t, `[keep]
public = ["$RECALL_TEST_PUB/src/github.com/you"]

[recur]
env = ["RECALL_TEST_PUB=/srv/go"]

[recur.jobs.recall-sync]
schedule = "0 12 * * 1"
command = "echo ran with $RECALL_TEST_PUB"
`)
	rc, err := recurMain("run", []string{"run", "recall-sync"}, false, "cron", "/x/bin/recall")
	if err != nil || rc != 0 {
		t.Errorf("recur run recall-sync = %d, %v; want it to run", rc, err)
	}
	data, _ := os.ReadFile(filepath.Join(recur.StateDir(home), "recall-sync.log"))
	if !strings.Contains(string(data), "ran with /srv/go") {
		t.Errorf("job log = %q, want the job's output", data)
	}
	// list reads every key and refuses the path where it has no value.
	if rc, err := recurMain("list", []string{"list"}, false, "cron", "/x/bin/recall"); err == nil || rc != 2 || !strings.Contains(err.Error(), "reads $RECALL_TEST_PUB") {
		t.Errorf("recur list = %d, %v; want the path refused", rc, err)
	}
}

// A job with no schedule doesn't stop another job's run.
func TestRecurRunSurvivesAnotherJobWithNoSchedule(t *testing.T) {
	fakeStatusCrontab(t)
	home := tempHome(t, `[recur.jobs.recall-sync]
schedule = "0 12 * * 1"
command = "echo ran"

[recur.jobs.backup]
command = "echo backup"
`)
	rc, err := recurMain("run", []string{"run", "recall-sync"}, false, "cron", "/x/bin/recall")
	if err != nil || rc != 0 {
		t.Errorf("recur run recall-sync = %d, %v; want it to run", rc, err)
	}
	data, _ := os.ReadFile(filepath.Join(recur.StateDir(home), "recall-sync.log"))
	if !strings.Contains(string(data), "ran") {
		t.Errorf("job log = %q, want the job's output", data)
	}
	// The job with no schedule is refused when it is the one run.
	if rc, err := recurMain("run", []string{"run", "backup"}, false, "cron", "/x/bin/recall"); err == nil || rc != 2 || !strings.Contains(err.Error(), `job "backup" has no schedule`) {
		t.Errorf("recur run backup = %d, %v; want its missing schedule refused", rc, err)
	}
}

// debianRoot is a system root with Debian's cron and a UTC system zone.
func debianRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	info := filepath.Join(root, "var", "lib", "dpkg", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info, "cron.list"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "timezone"), []byte("Etc/UTC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// recur sync and doctor warn about a cron_tz Debian's cron ignores, and
// recur sync still writes it.
func TestCronTZOnACronThatIgnoresIt(t *testing.T) {
	tab := fakeStatusCrontab(t)
	tempHome(t, "[recur]\ncron_tz = \"America/Los_Angeles\"\n\n[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n")
	cronRoot = debianRoot(t)
	t.Cleanup(func() { cronRoot = "" })
	var rc int
	var err error
	stderr := captureStderr(t, func() {
		captureStdout(t, func() { rc, err = recurMain("sync", []string{"sync"}, false, "cron", "/x/bin/recall") })
	})
	if err != nil || rc != 0 {
		t.Fatalf("recur sync = %d, %v", rc, err)
	}
	if !strings.Contains(stderr, "ignores CRON_TZ") || !strings.Contains(stderr, "leave recur.cron_tz unset") {
		t.Errorf("recur sync stderr = %q, want the warning", stderr)
	}
	if data, _ := os.ReadFile(tab); !strings.Contains(string(data), "CRON_TZ=America/Los_Angeles") {
		t.Errorf("crontab = %q, want CRON_TZ still written", data)
	}
}

func TestDoctorWarnsAboutAnIgnoredCronTZ(t *testing.T) {
	f := newDoctorFixture(t, "[recur]\ncron_tz = \"America/Los_Angeles\"\n")
	f.deps.sysRoot = debianRoot(t)
	_, out := f.run(t, doctorOpts{})
	wantIn(t, out, "ignores CRON_TZ")
	f.deps.sysRoot = ""
	if _, out := f.run(t, doctorOpts{}); strings.Contains(out, "CRON_TZ") {
		t.Errorf("doctor with no system root to read warned:\n%s", out)
	}
}
