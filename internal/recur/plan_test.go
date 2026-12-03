package recur

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// planSettings declares on and turns off off; off has a command unless bare.
func planSettings(tz string, on []string, off ...string) *config.Settings {
	s := &config.Settings{Recur: config.RecurSettings{CronTZ: tz, Jobs: jobs(on...), Off: map[string]config.Job{}}}
	for _, n := range off {
		j := config.Job{Name: n, Command: "x", Source: config.Origin{File: "/cfg/config.toml", Line: 1}}
		if n == "bare" {
			j = config.Job{Name: n}
		}
		s.Recur.Off[n] = j
	}
	return s
}

func planNow(t *testing.T, sched string, s *config.Settings, home string) Plan {
	t.Helper()
	p, sc, err := PlanSync(s, sched, "/x/bin/recall", "", home)
	if err != nil || sc == nil {
		t.Fatalf("PlanSync: %v", err)
	}
	return p
}

func installNow(t *testing.T, sched string, s *config.Settings, home string) {
	t.Helper()
	_, sc, err := PlanSync(s, sched, "/x/bin/recall", "", home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Sync(s.Recur.Jobs, false, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestPlanSyncCron(t *testing.T) {
	read := fakeCrontab(t, "")
	home := t.TempDir()
	p := planNow(t, "cron", planSettings("", []string{"a"}), home)
	if want := []Change{{Op: "add", Job: "a"}}; !reflect.DeepEqual(p.Changes, want) || !p.Stale() {
		t.Errorf("add: %+v, want %+v", p.Changes, want)
	}
	if got, _ := read(); got != "" {
		t.Errorf("plan wrote the crontab: %q", got)
	}
	installNow(t, "cron", planSettings("", []string{"a", "b", "c"}), home)
	if p := planNow(t, "cron", planSettings("", []string{"a", "b", "c"}), home); p.Stale() || p.Changes != nil {
		t.Errorf("in sync: %+v", p)
	}

	moved := planSettings("", []string{"b", "c"})
	a := jobs("a")["a"]
	a.Schedule = "0 13 * * 1"
	moved.Recur.Jobs["a"] = a
	p = planNow(t, "cron", moved, home)
	if want := []Change{{Op: "update", Job: "a"}}; !reflect.DeepEqual(p.Changes, want) || len(p.Actions) != 2 {
		t.Errorf("update: %+v, want %+v", p, want)
	}

	p = planNow(t, "cron", planSettings("", []string{"a"}, "b", "bare"), home)
	want := []Change{{Op: "remove", Job: "b", Off: true}, {Op: "remove", Job: "c", Undeclared: true}}
	if !reflect.DeepEqual(p.Changes, want) {
		t.Errorf("remove: %+v, want %+v", p.Changes, want)
	}
	if p := planNow(t, "cron", planSettings("", []string{"a", "b"}, "bare"), home); !reflect.DeepEqual(p.Changes, []Change{{Op: "remove", Job: "c", Undeclared: true}}) {
		t.Errorf("remove undeclared: %+v", p.Changes)
	}
	bare := planSettings("", []string{"a", "b"})
	bare.Recur.Off["c"] = config.Job{Name: "c"}
	if p := planNow(t, "cron", bare, home); !reflect.DeepEqual(p.Changes, []Change{{Op: "remove", Job: "c"}}) {
		t.Errorf("remove off without a command: %+v", p.Changes)
	}

	empty := planSettings("", []string{"a", "b"})
	empty.Recur.Off["c"] = config.Job{Name: "c", Source: config.Origin{File: "/cfg/config.toml", Line: 3}}
	if p := planNow(t, "cron", empty, home); !reflect.DeepEqual(p.Changes, []Change{{Op: "remove", Job: "c", Off: true}}) {
		t.Errorf("remove off with an empty command: %+v", p.Changes)
	}

	p = planNow(t, "cron", planSettings("UTC", []string{"a", "b", "c"}), home)
	if want := []Change{{Op: "timezone", TZ: "UTC"}}; !reflect.DeepEqual(p.Changes, want) {
		t.Errorf("timezone: %+v, want %+v", p.Changes, want)
	}
	installNow(t, "cron", planSettings("UTC", []string{"a", "b", "c"}), home)
	if p := planNow(t, "cron", planSettings("", []string{"a", "b", "c"}), home); !reflect.DeepEqual(p.Changes, []Change{{Op: "timezone"}}) {
		t.Errorf("timezone removed: %+v", p.Changes)
	}
}

func TestPlanSyncCronRewrite(t *testing.T) {
	read, tab := fakeCrontabAt(t, "")
	home := t.TempDir()
	s := planSettings("", []string{"a"})
	installNow(t, "cron", s, home)
	if err := os.WriteFile(tab, []byte(mustRead(t, read)+"0 8 * * * echo mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := planNow(t, "cron", s, home)
	if want := []Change{{Op: "rewrite"}}; !reflect.DeepEqual(p.Changes, want) {
		t.Errorf("rewrite: %+v, want %+v", p.Changes, want)
	}
}

func TestPlanSyncLaunchd(t *testing.T) {
	loaded := fakeLaunchctl(t, false)
	home := t.TempDir()
	installNow(t, "launchd", planSettings("", []string{"a", "b"}), home)
	os.Remove(filepath.Join(loaded, config.RecurPrefix+".a"))
	p := planNow(t, "launchd", planSettings("", []string{"a"}, "b"), home)
	want := []Change{{Op: "add", Job: "a"}, {Op: "remove", Job: "b", Off: true}}
	if !reflect.DeepEqual(p.Changes, want) {
		t.Errorf("launchd: %+v, want %+v", p.Changes, want)
	}
	if p.Actions[0].Op != "load" {
		t.Errorf("actions = %+v, want a load first", p.Actions)
	}
	installNow(t, "launchd", planSettings("", []string{"a"}), home)
	moved := planSettings("", []string{"a"})
	a := moved.Recur.Jobs["a"]
	a.Schedule = "0 13 * * 1"
	moved.Recur.Jobs["a"] = a
	p = planNow(t, "launchd", moved, home)
	if want := []Change{{Op: "update", Job: "a"}}; !reflect.DeepEqual(p.Changes, want) {
		t.Errorf("launchd update: %+v, want %+v", p.Changes, want)
	}
}

// A hand-made agent whose label holds a space reads as a job of that name.
func TestPlanSyncLaunchdSpacedLabel(t *testing.T) {
	fakeLaunchctl(t, false)
	home := t.TempDir()
	agents := AgentsDir(home)
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, config.RecurPrefix+".my job.plist"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := planNow(t, "launchd", planSettings("", nil), home)
	if want := []Change{{Op: "remove", Job: "my job", Undeclared: true}}; !reflect.DeepEqual(p.Changes, want) {
		t.Errorf("changes = %+v, want %+v", p.Changes, want)
	}
}

// Two stale lines for one job are one update.
func TestPlanSyncCronTwoStaleLines(t *testing.T) {
	read, tab := fakeCrontabAt(t, "")
	home := t.TempDir()
	installNow(t, "cron", planSettings("", []string{"a"}), home)
	cur := mustRead(t, read)
	line := "0 12 * * 1 /x/bin/recall recur run a"
	if !strings.Contains(cur, line+"\n") {
		t.Fatalf("crontab = %q", cur)
	}
	cur = strings.Replace(cur, line+"\n", "0 9 * * 1 /x/bin/recall recur run a\n0 10 * * 1 /x/bin/recall recur run a\n", 1)
	if err := os.WriteFile(tab, []byte(cur), 0o644); err != nil {
		t.Fatal(err)
	}
	p := planNow(t, "cron", planSettings("", []string{"a"}), home)
	if want := []Change{{Op: "update", Job: "a"}}; !reflect.DeepEqual(p.Changes, want) || len(p.Actions) != 3 {
		t.Errorf("plan = %+v, want %+v from 3 actions", p, want)
	}
}

func TestLineJob(t *testing.T) {
	for line, want := range map[string]string{
		"0 12 * * 1 RECALL_CONFIG=/c /x/bin/recall recur run a": "a",
		"0 12 * * 1 '/x y/recall' recur run 'b'":                "b",
		"CRON_TZ=UTC":                                           "",
		"# BEGIN recall-recur test.prefix (generated by recall; edit [recur.jobs] in your recall config, then run recall recur run)": "",
		"# END recall-recur test.prefix": "",
	} {
		if got := lineJob(line); got != want {
			t.Errorf("lineJob(%q) = %q, want %q", line, got, want)
		}
	}
}
