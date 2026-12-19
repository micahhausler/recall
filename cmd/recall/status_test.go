package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
)

var statusNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

const statusSelf = "/x/bin/recall"

type statusFixture struct {
	home string
	env  *archiveEnv
	deps statusDeps
	st   *store.Mem
	tab  string
}

// fakeStatusCrontab puts a crontab backed by a temp file first on PATH.
func fakeStatusCrontab(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nF=\"$(dirname \"$0\")/tab\"\nif [ \"$1\" = \"-l\" ]; then [ -f \"$F\" ] && exec cat \"$F\"; echo \"crontab: no crontab for you\" >&2; exit 1; fi\ncat > \"$F\"\n"
	if err := os.WriteFile(filepath.Join(dir, "crontab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return filepath.Join(dir, "tab")
}

func newStatusFixture(t *testing.T, toml string) *statusFixture {
	t.Helper()
	// Status reads RECALL_CONFIG into the jobs it compares.
	t.Setenv(config.EnvVar, "")
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home, ".config", "recall", "config.toml")
	if toml != "" {
		if err := os.MkdirAll(filepath.Dir(base), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(base, []byte(toml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := config.Load(base)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := c.Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	hs, err := adapters.Enabled(settings)
	if err != nil {
		t.Fatal(err)
	}
	f := &statusFixture{home: home, st: store.NewMem(), tab: fakeStatusCrontab(t)}
	f.env = &archiveEnv{home: home, settings: settings, harnesses: hs, clk: &clock.Fake{T: statusNow}}
	f.deps = statusDeps{
		base:      base,
		scheduler: "cron",
		self:      statusSelf,
		loc:       time.UTC,
		openStore: func(context.Context, *archiveEnv) (store.Store, error) { return f.st, nil },
	}
	return f
}

func (f *statusFixture) run(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	writeStatus(context.Background(), &b, f.env, f.deps)
	return b.String()
}

// installJobs syncs the declared jobs into the fake crontab.
func (f *statusFixture) installJobs(t *testing.T) {
	t.Helper()
	setup, err := recur.LoadSetup(f.env.settings, statusSelf, "", f.home)
	if err != nil {
		t.Fatal(err)
	}
	sched, err := recur.New("cron", setup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sched.Sync(f.env.settings.Recur.Jobs, false, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func writeAt(t *testing.T, path, data string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func wantLines(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w+"\n") {
			t.Errorf("status lacks line %q:\n%s", w, out)
		}
	}
}

func TestStatusFreshMachine(t *testing.T) {
	f := newStatusFixture(t, "")
	out := f.run(t)
	wantLines(t, out,
		"config:    ~/.config/recall/config.toml (missing)",
		"host:      laptop-a",
		"store:     fs, ~/recall-store",
		"agents:    claude",
		"           off: `recall config set harness.claude.enabled false`",
		"proposing: none yet; `recall init --claim` makes this machine the proposing one",
		"sync:      never run; `recall sync` runs each step that's due",
		"timer:     none",
		"archive:   off; `recall init` offers the timer",
		"observe:   off; `recall init` offers the timer",
		"propose:   no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine",
		"proposals: none pending",
	)
	if strings.Contains(out, f.home) {
		t.Errorf("status prints the home directory:\n%s", out)
	}
}

// A config an older init left with [hooks] shows no hook line: nothing
// runs a step a timer job doesn't.
func TestStatusIgnoresLeftoverHooks(t *testing.T) {
	f := newStatusFixture(t, "[hooks]\nmap = true\narchive = true\nlearn_every = 7\n")
	dir := hookStateDir(f.env)
	writeAt(t, filepath.Join(dir, "hook-archive.stamp"), "", time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC))
	writeAt(t, filepath.Join(dir, "hook.log"), "--- 2026-11-18T09:00:00Z recall hook work\n", statusNow)
	out := f.run(t)
	wantLines(t, out,
		"timer:     none",
		"archive:   off; `recall init` offers the timer",
		"observe:   off; `recall init` offers the timer",
		"propose:   no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine",
	)
	if strings.Contains(out, "session-end") || strings.Contains(out, "hooks.") {
		t.Errorf("status prints a hook line:\n%s", out)
	}
}

func TestStatusRecurMachine(t *testing.T) {
	toml := `[recur.jobs.weekly]
schedule = "0 12 * * 1"
command = "recall archive && recall observe"

[recur.jobs.propose]
schedule = "0 13 * * 1"
command = "recall learn run"
`
	f := newStatusFixture(t, toml)
	f.installJobs(t)
	if err := loop.TakeClaim(context.Background(), f.st, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(recur.StateDir(f.home), "weekly.log"),
		"=== 2026-11-09T12:00:00Z start weekly: x\n=== 2026-11-09T12:01:00Z exit 0\n"+
			"=== 2026-11-16T12:00:00Z start weekly: x\nboom\n=== 2026-11-16T12:02:00Z exit 3\n", statusNow)
	out := f.run(t)
	wantLines(t, out,
		"timer:     cron, 2 jobs installed",
		"archive:   timer job weekly (0 12 * * 1), last run 2026-11-16 12:00, exit 3",
		"           off: `recall config set recur.jobs.weekly.enabled false`, then `recall recur sync`",
		"           turning off job weekly also turns off observe",
		"observe:   timer job weekly (0 12 * * 1), last run 2026-11-16 12:00, exit 3",
		"           off: `recall config set recur.jobs.weekly.enabled false`, then `recall recur sync`",
		"           turning off job weekly also turns off archive",
		"propose:   timer job propose (0 13 * * 1), never run",
		"           off: `recall config set recur.jobs.propose.enabled false`, then `recall recur sync`",
	)

	// A declared job the crontab lacks is drift.
	if err := os.WriteFile(f.tab, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t), "timer:     cron, out of date; `recall recur sync` installs the recur jobs propose and weekly")
	if got, _ := os.ReadFile(f.tab); len(got) != 0 {
		t.Errorf("status wrote the crontab while it was out of date:\n%s", got)
	}
}

func TestStatusS3Store(t *testing.T) {
	f := newStatusFixture(t, "[store]\nkind = \"s3\"\n\n[store.s3]\nbucket = \"example-bucket\"\nregion = \"us-west-2\"\nprofile = \"recall-run\"\n")
	retrieved := 0
	f.deps.loadAWS = func(context.Context, config.S3Settings) (aws.Config, error) {
		return aws.Config{Region: "us-west-2",
			ConfigSources: []interface{}{awsconfig.SharedConfig{RoleARN: "arn:aws:iam::123456789012:role/recall-run"}},
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				retrieved++
				return aws.Credentials{}, errors.New("sts:AssumeRole")
			})}, nil
	}
	f.st.Put(context.Background(), "claude/laptop-a/2026/W45.tar.zst", strings.NewReader("x"))
	f.st.Put(context.Background(), "claude/laptop-a/2026/W46.tar.zst", strings.NewReader("x"))
	f.st.Put(context.Background(), "claude/laptop-b/2026/W47.tar.zst", strings.NewReader("x"))
	wantLines(t, f.run(t), "store:     s3, s3://example-bucket (us-west-2)",
		"           profile: recall-run",
		"           account: 123456789012, from the config; `recall config doctor` checks the credentials can write",
		"           claude uploads: 2 weeks from laptop-a, the last 2026-W46")
	if retrieved != 0 {
		t.Errorf("status retrieved credentials %d times", retrieved)
	}
	f.deps.loadAWS = func(context.Context, config.S3Settings) (aws.Config, error) {
		return aws.Config{}, errors.New("failed to load profile: arn:aws:iam::123456789012:user/you")
	}
	out := f.run(t)
	wantLines(t, out, "           aws config: failed to load profile: arn:aws:iam::123456789012:user/you")
}

// Status names this machine's uploads on any store.
func TestStatusNoUploadsYet(t *testing.T) {
	f := newStatusFixture(t, "")
	wantLines(t, f.run(t), "           claude uploads: none from laptop-a yet")
}

// An s3 store with no bucket fails to load, and the error names the fix.
func TestStatusCommandS3WithoutBucket(t *testing.T) {
	tempHome(t, "[store]\nkind = \"s3\"\n")
	fakeStatusCrontab(t)
	code, _, errText := capture(t, "status")
	if code == 0 || !strings.Contains(errText, "recall config set store.s3.bucket <name>") {
		t.Errorf("recall status = %d, %q; want the unset-bucket fix", code, errText)
	}
	if home, _ := os.UserHomeDir(); strings.Contains(errText, home) {
		t.Errorf("recall status printed the home directory: %q", errText)
	}
}

// failingStore fails every call and counts them.
type failingStore struct {
	store.Store
	calls int
}

func (s *failingStore) fail() error {
	s.calls++
	return errors.New("connection refused after 3 attempts")
}
func (s *failingStore) Get(context.Context, string) (io.ReadCloser, error) { return nil, s.fail() }
func (s *failingStore) List(context.Context, string) ([]string, error)     { return nil, s.fail() }
func (s *failingStore) Head(context.Context, string) (store.Info, error) {
	return store.Info{}, s.fail()
}

func TestStatusStoreFailsOnFirstRead(t *testing.T) {
	f := newStatusFixture(t, "")
	fs := &failingStore{}
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) { return fs, nil }
	out := f.run(t)
	wantLines(t, out,
		"store:     fs, ~/recall-store; unreachable: connection refused after 3 attempts",
		"proposing: unknown; the store is unreachable",
		"proposals: unknown; the store is unreachable",
	)
	if n := strings.Count(out, "connection refused"); n != 1 {
		t.Errorf("the store error printed %d times, want once:\n%s", n, out)
	}
	if fs.calls != 1 {
		t.Errorf("status made %d store calls after the first failed, want 1", fs.calls)
	}

	// A local copy is counted, and labeled as this machine's.
	local := &learn.Ledger{Reviews: []learn.Review{{Title: "a", Where: "w1", Verdict: review.Pending}}}
	if err := local.Save(config.LedgerPath(f.home)); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t), "proposals: 1 pending in this machine's copy; the store is unreachable")
}

func TestScrubStatus(t *testing.T) {
	cases := map[string]string{
		"arn:aws:sts::123456789012:assumed-role/run/you is not authorized": "arn:aws:sts::123456789012:assumed-role/run/you is not authorized",
		"account 123456789012 denied":                                      "account 123456789012 denied",
		"/home/you/x and /home/you2/x and /home/you":                       "~/x and /home/you2/x and ~",
		"open /home/you: denied; /home/you.bak/y":                          "open ~: denied; /home/you.bak/y",
	}
	for in, want := range cases {
		if got := scrubStatus(in, "/home/you"); got != want {
			t.Errorf("scrubStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStatusNamesTheProposingMachine(t *testing.T) {
	f := newStatusFixture(t, "")
	if err := loop.TakeClaim(context.Background(), f.st, "laptop-b"); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t),
		"proposing: laptop-b, not this machine",
		"archive:   off; `recall init` offers the timer",
		"propose:   not this machine; laptop-b proposes",
	)
}

// Only the proposing machine shows a job that covers propose.
func TestStatusProposeFollowsTheClaim(t *testing.T) {
	f := newStatusFixture(t, doctorTimerTOML)
	f.installJobs(t)
	out := f.run(t)
	wantLines(t, out,
		"archive:   timer job recall-sync (0 12 * * 1), never run",
		"           turning off job recall-sync also turns off observe",
		"propose:   no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine",
	)
	if strings.Contains(out, "propose:   timer job") || strings.Count(out, "off: `recall config set recur.jobs.recall-sync") != 2 {
		t.Errorf("unclaimed store shows the propose job:\n%s", out)
	}

	if err := loop.TakeClaim(context.Background(), f.st, "laptop-b"); err != nil {
		t.Fatal(err)
	}
	out = f.run(t)
	wantLines(t, out,
		"           turning off job recall-sync also turns off observe",
		"propose:   not this machine; laptop-b proposes",
	)
	if strings.Contains(out, "propose:   timer job") || strings.Count(out, "off: `recall config set recur.jobs.recall-sync") != 2 {
		t.Errorf("joined machine shows the propose job:\n%s", out)
	}

	f.st = store.NewMem()
	if err := loop.TakeClaim(context.Background(), f.st, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t),
		"           turning off job recall-sync also turns off observe and propose",
		"propose:   timer job recall-sync (0 12 * * 1), never run",
	)
}

// An installed timer the config turned off is one a sync removes.
func TestStatusTimerTurnedOffStillInstalled(t *testing.T) {
	on := newStatusFixture(t, doctorTimerTOML)
	on.installJobs(t)
	tab, err := os.ReadFile(on.tab)
	if err != nil {
		t.Fatal(err)
	}
	f := newStatusFixture(t, doctorTimerTOML+"enabled = false\n")
	f.deps.self = on.deps.self
	if err := os.WriteFile(f.tab, tab, 0o644); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t), "timer:     cron, out of date; `recall recur sync` removes the timer")
}

// A timer --reconfigure turned off stays off for plain init.
func TestStatusTimerTurnedOff(t *testing.T) {
	f := newStatusFixture(t, "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\nenabled = false\n")
	wantLines(t, f.run(t),
		"timer:     none",
		"archive:   off; `recall init --reconfigure` turns the timer back on",
		"observe:   off; `recall init --reconfigure` turns the timer back on",
		"propose:   no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine",
	)
}

func TestStatusCountsPendingProposals(t *testing.T) {
	f := newStatusFixture(t, "")
	l := &learn.Ledger{Reviews: []learn.Review{
		{Title: "a", Where: "w1", Verdict: review.Pending},
		{Title: "b", Where: "w2", Verdict: review.Pending},
		{Title: "c", Where: "w3", Verdict: "merged"},
	}}
	if _, err := learn.PutStoreLedger(context.Background(), f.st, l, statusNow); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t), "proposals: 2 pending; `recall proposals` lists them")

	// With no store ledger, the local one counts.
	f.st = store.NewMem()
	local := &learn.Ledger{Reviews: []learn.Review{{Title: "a", Where: "w1", Verdict: review.Pending}}}
	if err := local.Save(config.LedgerPath(f.home)); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t), "proposals: 1 pending; `recall proposals` lists them")

	// On the proposing machine a newer local copy wins over the store's.
	if err := loop.TakeClaim(context.Background(), f.st, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := learn.PutStoreLedger(context.Background(), f.st, &learn.Ledger{}, statusNow); err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t), "proposals: 1 pending; `recall proposals` lists them")
}

func TestStatusUnreachableStore(t *testing.T) {
	f := newStatusFixture(t, "")
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) {
		return nil, errors.New("arn:aws:iam::123456789012:role/run is not authorized under " + f.home)
	}
	out := f.run(t)
	wantLines(t, out,
		"store:     fs, ~/recall-store; unreachable: arn:aws:iam::123456789012:role/run is not authorized under ~",
		"proposing: unknown; the store is unreachable",
		"observe:   off; `recall init` offers the timer",
		"proposals: unknown; the store is unreachable",
	)
}

// A fs store that doesn't exist yet stays uncreated.
func TestStatusLeavesMissingFSStore(t *testing.T) {
	f := newStatusFixture(t, "")
	f.deps.openStore = nil
	wantLines(t, f.run(t), "store:     fs, ~/recall-store (not created yet)")
	if exists(f.env.settings.Store.Path) {
		t.Error("status created the fs store")
	}
}

type fileState struct {
	data string
	mod  time.Time
	mode fs.FileMode
}

func snapshot(t *testing.T, root string) map[string]fileState {
	t.Helper()
	m := map[string]fileState{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		s := fileState{mod: info.ModTime(), mode: info.Mode()}
		if !d.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s.data = string(data)
		}
		m[p] = s
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func storeSnapshot(t *testing.T, st store.Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	keys, err := st.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, k := range keys {
		r, err := st.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		r.Close()
		m[k] = string(data)
	}
	return m
}

func TestStatusChangesNothing(t *testing.T) {
	toml := "[recur.jobs.weekly]\nschedule = \"0 12 * * 1\"\ncommand = \"recall archive\"\n"
	f := newStatusFixture(t, toml)
	f.installJobs(t)
	writeAt(t, filepath.Join(hookStateDir(f.env), "hook.log"), "--- 2026-11-18T09:00:00Z recall hook work\n", statusNow)
	if err := loop.TakeClaim(context.Background(), f.st, "laptop-b"); err != nil {
		t.Fatal(err)
	}
	tab, _ := os.ReadFile(f.tab)
	home, st := snapshot(t, f.home), storeSnapshot(t, f.st)
	f.run(t)
	if got := snapshot(t, f.home); !reflect.DeepEqual(got, home) {
		t.Errorf("status changed the home directory:\nbefore %v\nafter  %v", home, got)
	}
	if got := storeSnapshot(t, f.st); !reflect.DeepEqual(got, st) {
		t.Errorf("status changed the store:\nbefore %v\nafter  %v", st, got)
	}
	if got, _ := os.ReadFile(f.tab); string(got) != string(tab) {
		t.Errorf("status changed the crontab:\nbefore %q\nafter  %q", tab, got)
	}
}

func TestStatusCommandWithNoConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(config.EnvVar, filepath.Join(home, "nowhere", "config.toml"))
	fakeStatusCrontab(t)
	code, out, errText := capture(t, "status")
	if code != 0 {
		t.Fatalf("recall status = %d, stderr %q", code, errText)
	}
	for _, w := range []string{"host:", "store:", "timer:", "proposals:"} {
		if !strings.Contains(out, w) {
			t.Errorf("recall status lacks %q:\n%s", w, out)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("recall status wrote into an empty home: %v", entries)
	}
}

func TestStatusCountsWaitingObservations(t *testing.T) {
	f := newStatusFixture(t, "[store]\nkind = \"s3\"\n\n[store.s3]\nbucket = \"example-bucket\"\nregion = \"us-west-2\"\n")
	if strings.Contains(f.run(t), "waiting:") {
		t.Error("status shows a waiting line with nothing waiting")
	}
	writeAt(t, filepath.Join(config.PendingDir(f.home), "analysis", "claude", "s1-abc.json"), "{}", statusNow)
	wantLines(t, f.run(t), "waiting:   1 objects wait; run `recall sync`")
}

// Status says who runs each import: unknown with the store down, nobody
// on an unclaimed store.
func TestStatusImports(t *testing.T) {
	const chat = "[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ncommand = [\"chat-history\"]\n"
	f := newStatusFixture(t, chat)
	wantLines(t, f.run(t),
		"imports:   run by `recall sync` on the proposing machine",
		"           chat: skipped here; no machine proposes for this store yet, and `recall init --claim` makes this one the proposing machine",
		"sync:      never run; `recall sync` runs each step that's due",
	)
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) { return nil, errors.New("no route to host") }
	wantLines(t, f.run(t), "           chat: unknown; the store is unreachable")
}

// An unreadable crontab shows on status and doctor.
func TestStatusDoctorUnreadableCrontab(t *testing.T) {
	f := newStatusFixture(t, "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n")
	script := "#!/bin/sh\nif [ \"$1\" = \"-l\" ]; then echo 'crontab: Permission denied' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.tab), "crontab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := f.run(t); !strings.Contains(out, "crontab -l: crontab: Permission denied") {
		t.Errorf("status:\n%s", out)
	}
	got := doctorTimer(f.env, doctorDeps{home: f.home, scheduler: "cron", self: statusSelf}, false)
	if len(got) != 1 || !strings.Contains(got[0].problem, "crontab -l: crontab: Permission denied") ||
		got[0].fix != "recall changes the crontab only once `crontab -l` succeeds: fix what it says; only if `crontab -l` says you have none, `crontab /dev/null` creates an empty one" {
		t.Errorf("doctor = %+v", got)
	}
}

// A changed launchd job reads as an update in doctor.
func TestDoctorTimerLaunchdUpdate(t *testing.T) {
	f := newStatusFixture(t, doctorTimerTOML)
	dir := t.TempDir()
	script := "#!/bin/sh\nD=\"$(dirname \"$0\")\"\nl() { b=\"${1##*/}\"; echo \"${b%.plist}\"; }\ncase \"$1\" in\nprint) [ -e \"$D/$(l \"$2\").on\" ] || exit 113 ;;\nbootout) rm -f \"$D/$(l \"$2\").on\" ;;\nbootstrap) touch \"$D/$(l \"$3\").on\" ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "launchctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, sched, err := recur.PlanSync(f.env.settings, "launchd", statusSelf, "", f.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sched.Sync(f.env.settings.Recur.Jobs, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	j := f.env.settings.Recur.Jobs[config.SyncJob]
	j.Schedule = "0 13 * * 1"
	f.env.settings.Recur.Jobs[config.SyncJob] = j
	got := doctorTimer(f.env, doctorDeps{home: f.home, scheduler: "launchd", self: statusSelf}, true)
	if len(got) != 1 || got[0].fix != "doctor updates the timer" || got[0].ask != "Update the timer?" ||
		len(got[0].detail) != 1 || got[0].detail[0] != "installed, out of date: "+config.RecurPrefix+"."+config.SyncJob {
		t.Errorf("doctor = %+v", got)
	}
}

// The init summary names jobs, never the CRON_TZ line.
func TestPlanScheduleSkipsCronTZ(t *testing.T) {
	old := initScheduler
	initScheduler = "cron"
	t.Cleanup(func() { initScheduler = old })
	tz := "[recur]\ncron_tz = \"America/Chicago\"\n\n"
	on := newStatusFixture(t, tz+doctorTimerTOML)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	on.deps.self = self
	setup, err := recur.LoadSetup(on.env.settings, self, "", on.home)
	if err != nil {
		t.Fatal(err)
	}
	sched, err := recur.New("cron", setup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sched.Sync(on.env.settings.Recur.Jobs, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	off := newStatusFixture(t, tz+doctorTimerTOML+"enabled = false\n")
	tab, _ := os.ReadFile(on.tab)
	if err := os.WriteFile(off.tab, tab, 0o644); err != nil {
		t.Fatal(err)
	}
	got, _, err := planSchedule(on.home, off.env.settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (schedChange{"remove", config.SyncJob}) {
		t.Errorf("planSchedule = %v, want only the timer removed", got)
	}
}

// The last sync's failed and held steps each get a line with the reason.
func TestStatusSyncDetails(t *testing.T) {
	f := newStatusFixture(t, "")
	writeAt(t, config.SyncStatePath(f.home), `{"started":"2026-11-16T12:00:00Z","steps":[`+
		`{"step":"archive","result":"failed","detail":"open `+f.home+`/x: denied"},`+
		`{"step":"observe","result":"ok","detail":"1 observed, 0 cached"},`+
		`{"step":"propose","result":"held","detail":"1 proposal held back"}]}`, statusNow)
	out := f.run(t)
	wantLines(t, out, "sync:      last run 2026-11-16 12:00: archive failed, observe ok, propose held\n"+
		"           archive: open ~/x: denied\n"+
		"           propose: 1 proposal held back")
	if strings.Contains(out, "1 observed") {
		t.Errorf("a step that ran fine shows its detail:\n%s", out)
	}
}

// On a shared store, upload is a step only `recall sync` runs.
func TestStatusUploadStep(t *testing.T) {
	s3 := "[store]\nkind = \"s3\"\n\n[store.s3]\nbucket = \"example-bucket\"\nregion = \"us-west-2\"\n"
	steps := "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive-chats run\"\n\n" +
		"[recur.jobs.learn]\nschedule = \"0 10 * * 1\"\ncommand = \"recall learn run\"\n"
	out := newStatusFixture(t, s3+steps).run(t)
	wantLines(t, out,
		"archive:   timer job archive-chats (0 9 * * 1), never run",
		"upload:    off; `recall init` offers the timer",
	)
	if out := newStatusFixture(t, steps).run(t); strings.Contains(out, "upload:") {
		t.Errorf("an fs store shows an upload step:\n%s", out)
	}
	out = newStatusFixture(t, s3+"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n").run(t)
	wantLines(t, out, "upload:    timer job recall-sync (0 12 * * 1), never run")
}

func TestStatusFactsWrite(t *testing.T) {
	const home = "/h"
	base := statusFacts{
		base:    home + "/.config/recall/config.toml",
		host:    "laptop-a",
		store:   storeFacts{kind: "fs", path: home + "/recall-store"},
		timer:   timerFacts{scheduler: "cron"},
		imports: []importFacts{{name: "notes"}},
	}
	tests := []struct {
		name string
		edit func(*statusFacts)
		want []string
	}{
		{
			name: "store down",
			edit: func(f *statusFacts) {
				f.store.err = errors.New("connection refused")
				f.steps = []stepFacts{{step: "propose"}}
				f.pending = 2
			},
			want: []string{
				"store:     fs, ~/recall-store; unreachable: connection refused",
				"proposing: unknown; the store is unreachable",
				"propose:   off; `recall init` offers the timer",
				"           notes: unknown; the store is unreachable",
				"proposals: 2 pending in this machine's copy; the store is unreachable",
			},
		},
		{
			name: "unclaimed",
			edit: func(f *statusFacts) {
				f.claimKnown = true
				f.steps = []stepFacts{{step: "propose", notHere: true}}
			},
			want: []string{
				"store:     fs, ~/recall-store",
				"proposing: none yet; `recall init --claim` makes this machine the proposing one",
				"propose:   no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine",
				"           notes: skipped here; no machine proposes for this store yet, and `recall init --claim` makes this one the proposing machine",
				"proposals: none pending",
			},
		},
		{
			name: "claimed elsewhere",
			edit: func(f *statusFacts) {
				f.claimKnown, f.claim = true, "laptop-b"
				f.steps = []stepFacts{{step: "propose", notHere: true}}
				f.pending = 1
			},
			want: []string{
				"store:     fs, ~/recall-store",
				"proposing: laptop-b, not this machine",
				"propose:   not this machine; laptop-b proposes",
				"           notes: run by laptop-b, skipped here",
				"proposals: 1 pending; `recall proposals` lists them",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			tc.edit(&f)
			var b strings.Builder
			f.write(&b, home, time.UTC, 0)
			want := strings.Join([]string{
				"config:    ~/.config/recall/config.toml",
				"host:      laptop-a",
				tc.want[0],
				"agents:    none enabled",
				tc.want[1],
				"timer:     none",
				tc.want[2],
				"sync:      never run; `recall sync` runs each step that's due",
				"imports:   run by `recall sync` on the proposing machine",
				tc.want[3],
				tc.want[4],
			}, "\n") + "\n"
			if got := b.String(); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestStatusFactsWriteSections(t *testing.T) {
	const home = "/h"
	tests := []struct {
		name string
		f    statusFacts
		want []string
	}{
		{
			name: "jobs and uploads",
			f: statusFacts{
				base:  home + "/.config/recall/config.toml",
				host:  "laptop-a",
				store: storeFacts{kind: "fs", path: home + "/recall-store"},
				uploads: []uploadFacts{
					{harness: "claude", weeks: 3, last: "2026-W46"},
					{harness: "codex", err: errors.New("access denied")},
				},
				agents:     []string{"claude", "codex"},
				claim:      "laptop-a",
				claimKnown: true, proposesHere: true,
				timer: timerFacts{scheduler: "cron", err: errors.New("crontab: bad line"), unreadable: true},
				steps: []stepFacts{{
					step:     "observe",
					jobs:     []stepJob{{name: "sync", also: []string{"propose"}}, {name: "observe"}},
					schedule: "0 * * * *",
					last:     runFacts{ran: true, when: statusNow, note: ", exit 0"},
				}},
			},
			want: []string{
				"config:    ~/.config/recall/config.toml",
				"host:      laptop-a",
				"store:     fs, ~/recall-store",
				"agents:    claude, codex",
				"           off: `recall config set harness.<name>.enabled false`",
				"           claude uploads: 3 weeks from laptop-a, the last 2026-W46",
				"           codex uploads: access denied",
				"proposing: this machine",
				"timer:     cron, unreadable: crontab: bad line",
				"observe:   timer job sync (0 * * * *), last run 2026-11-19 12:00, exit 0",
				"           off: `recall config set recur.jobs.sync.enabled false`, `recall config set recur.jobs.observe.enabled false`, then `recall recur sync`",
				"           turning off job sync also turns off propose",
				"sync:      never run; `recall sync` runs each step that's due",
				"proposals: none pending",
			},
		},
		{
			name: "s3 with an aws config error",
			f: statusFacts{
				base:       home + "/.config/recall/config.toml",
				host:       "laptop-a",
				store:      storeFacts{kind: "s3", bucket: "recall-example", aws: &awsFacts{err: errors.New("load: " + home + "/.aws/config: bad section")}},
				agents:     []string{"claude"},
				claimKnown: true,
				timer:      timerFacts{scheduler: "cron", err: errors.New("no crontab command")},
			},
			want: []string{
				"config:    ~/.config/recall/config.toml",
				"host:      laptop-a",
				"store:     s3, s3://recall-example",
				"           profile: the default credential chain",
				"           aws config: load: ~/.aws/config: bad section",
				"agents:    claude",
				"           off: `recall config set harness.claude.enabled false`",
				"proposing: none yet; `recall init --claim` makes this machine the proposing one",
				"timer:     cron: no crontab command",
				"sync:      never run; `recall sync` runs each step that's due",
				"proposals: none pending",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			tc.f.write(&b, home, time.UTC, 0)
			if got, want := b.String(), strings.Join(tc.want, "\n")+"\n"; got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// Sessions observe failed to map are named, and a held one says so.
func TestStatusNamesFailingSessions(t *testing.T) {
	f := newStatusFixture(t, "")
	err := loop.Failures{
		"claude/s1 @laptop-a": {Content: "1@x", Tries: loop.MaxSessionTries, Err: "the model can't read this one"},
		"claude/s2 @laptop-a": {Content: "2@x", Tries: 1, Err: "boom"},
	}.Save(f.home)
	if err != nil {
		t.Fatal(err)
	}
	wantLines(t, f.run(t),
		"failing:   2 session(s) observe failed to map; it tries them after the rest",
		"           claude/s1 @laptop-a: skipped until it changes, after 3 failed passes: the model can't read this one",
		"           claude/s2 @laptop-a: boom",
	)
}
