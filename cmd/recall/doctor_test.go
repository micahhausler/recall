package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/micahhausler/recall/internal/store"
)

const doctorTimerTOML = `[recur.jobs.recall-sync]
schedule = "0 12 * * 1"
command = "recall sync"
`

type doctorFixture struct {
	home, base, bin, tab string
	st                   *store.Mem
	deps                 doctorDeps
}

// newDoctorFixture is a healthy machine: its context file in git, the
// runner's CLI and a signed-in gh on PATH, and a fake crontab.
func newDoctorFixture(t *testing.T, toml string) *doctorFixture {
	t.Helper()
	t.Setenv(config.EnvVar, "")
	isolateGit(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &doctorFixture{home: home, base: filepath.Join(home, ".config", "recall", "config.toml"), st: store.NewMem()}
	f.tab = fakeStatusCrontab(t)
	f.bin = t.TempDir()
	f.script(t, "claude", "exit 0")
	f.script(t, "gh", "exit 0")
	t.Setenv("PATH", f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	schedulerPATH = func(string) string { return f.bin }
	t.Cleanup(func() { schedulerPATH = recur.DefaultPATH })
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, filepath.Join(home, ".claude"), "init", "-q")
	f.write(t, filepath.Join(home, ".claude", "CLAUDE.md"), "# Notes\n\n- Keep it short.\n")
	if toml != "" {
		f.write(t, f.base, toml)
	}
	f.deps = doctorDeps{
		home: home, base: f.base, hostname: "laptop-a", goos: "linux",
		scheduler: "cron", self: statusSelf, gh: "gh",
		clk:      &clock.Fake{T: statusNow},
		lookPath: exec.LookPath,
		newEnv: func(s *config.Settings) (*archiveEnv, error) {
			hs, err := adapters.Enabled(s)
			if err != nil {
				return nil, err
			}
			for i := range hs {
				hs[i] = stubInventoryHarness{hs[i]}
			}
			return &archiveEnv{home: home, settings: s, harnesses: hs, clk: &clock.Fake{T: statusNow}}, nil
		},
		openStore: func(context.Context, *archiveEnv) (store.Store, error) { return f.st, nil },
	}
	return f
}

func (f *doctorFixture) script(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (f *doctorFixture) write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// answer gives doctor a terminal that types keys.
func (f *doctorFixture) answer(out io.Writer, keys string) {
	f.deps.ask = prompt.New(strings.NewReader(keys), out, (&prompt.FakeRaw{}).Raw)
}

func (f *doctorFixture) run(t *testing.T, o doctorOpts) (int, string) {
	t.Helper()
	f.deps.ask = nil
	var b bytes.Buffer
	code := runDoctor(context.Background(), &b, f.deps, o)
	return code, b.String()
}

func (f *doctorFixture) runWith(t *testing.T, o doctorOpts, keys string) (int, string) {
	t.Helper()
	var b bytes.Buffer
	f.answer(&b, keys)
	code := runDoctor(context.Background(), &b, f.deps, o)
	return code, b.String()
}

func wantIn(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func TestDoctorHealthy(t *testing.T) {
	f := newDoctorFixture(t, "")
	code, out := f.run(t, doctorOpts{})
	if code != 0 || out != "recall config doctor: nothing to fix\n" {
		t.Errorf("healthy = %d:\n%s", code, out)
	}
}

func TestDoctorTimer(t *testing.T) {
	f := newDoctorFixture(t, doctorTimerTOML)
	code, out := f.run(t, doctorOpts{dryRun: true})
	if code != 1 {
		t.Errorf("dry run = %d", code)
	}
	wantIn(t, out, "- timer: cron doesn't match the declared jobs", "declared, not installed: ", "fix: doctor installs the timer in a terminal, or with --yes", "--dry-run changed nothing")
	if _, err := os.Stat(f.tab); err == nil {
		t.Error("--dry-run wrote the crontab")
	}

	code, out = f.run(t, doctorOpts{yes: true})
	if code != 0 {
		t.Errorf("--yes = %d:\n%s", code, out)
	}
	wantIn(t, out, "  fixed\n", "recall config doctor: fixed 1 problem")
	tab, _ := os.ReadFile(f.tab)
	if !strings.Contains(string(tab), "recall recur run recall-sync") {
		t.Errorf("crontab = %s", tab)
	}
	if code, out = f.run(t, doctorOpts{}); code != 0 || out != "recall config doctor: nothing to fix\n" {
		t.Errorf("second run = %d:\n%s", code, out)
	}

	// Installed and no longer declared.
	f.write(t, f.base, "")
	_, out = f.run(t, doctorOpts{dryRun: true})
	wantIn(t, out, "installed, not declared: ", "fix: doctor removes the timer in a terminal, or with --yes\n")

	// Installed and turned off.
	f.write(t, f.base, doctorTimerTOML+"enabled = false\n")
	_, out = f.run(t, doctorOpts{dryRun: true})
	wantIn(t, out, "installed, turned off: ", "fix: doctor removes the timer in a terminal, or with --yes\n")
	if strings.Contains(out, "reinstall") {
		t.Errorf("removal says reinstall:\n%s", out)
	}
	code, out = f.runWith(t, doctorOpts{}, "\r")
	if code != 0 {
		t.Errorf("remove = %d:\n%s", code, out)
	}
	wantIn(t, out, "Remove the timer? [Y/n]")
	if tab, _ := os.ReadFile(f.tab); strings.Contains(string(tab), "recall-sync") {
		t.Errorf("crontab still runs the timer: %s", tab)
	}
}

// A new schedule on cron is a new line and an old one: a reinstall.
func TestDoctorTimerScheduleChange(t *testing.T) {
	f := newDoctorFixture(t, doctorTimerTOML)
	if code, out := f.run(t, doctorOpts{yes: true}); code != 0 {
		t.Fatalf("install = %d:\n%s", code, out)
	}
	f.write(t, f.base, strings.Replace(doctorTimerTOML, "0 12 * * 1", "0 9 * * 2", 1))
	_, out := f.run(t, doctorOpts{dryRun: true})
	wantIn(t, out, "installed, out of date: 0 12 * * 1", "declared, replaces the installed line: 0 9 * * 2", "fix: doctor updates the timer in a terminal, or with --yes\n")
	if strings.Contains(out, "turned off") || strings.Contains(out, "not declared") {
		t.Errorf("a schedule change reads as a removal:\n%s", out)
	}
	_, out = f.runWith(t, doctorOpts{}, "\r")
	wantIn(t, out, "Update the timer? [Y/n]", "fix: say yes, and doctor updates the timer\n")
}

// CRON_TZ is part of the block, not a job.
func TestDoctorTimerCronTZ(t *testing.T) {
	tz := "[recur]\ncron_tz = \"America/Chicago\"\n\n"
	f := newDoctorFixture(t, tz+doctorTimerTOML)
	if code, out := f.run(t, doctorOpts{yes: true}); code != 0 {
		t.Fatalf("install = %d:\n%s", code, out)
	}
	f.write(t, f.base, tz+doctorTimerTOML+"enabled = false\n")
	_, out := f.runWith(t, doctorOpts{}, "\r")
	wantIn(t, out, "installed, turned off: ", "Remove the timer? [Y/n]")
	if strings.Contains(out, "turned off: CRON_TZ") {
		t.Errorf("CRON_TZ reads as a job:\n%s", out)
	}
}

// Removing a job other than the timer doesn't call it the timer.
func TestDoctorRemovesTurnedOffJobs(t *testing.T) {
	weekly := "[recur.jobs.weekly]\nschedule = \"0 13 * * 1\"\ncommand = \"recall archive\"\n"
	f := newDoctorFixture(t, doctorTimerTOML+"\n"+weekly)
	if code, out := f.run(t, doctorOpts{yes: true}); code != 0 {
		t.Fatalf("install = %d:\n%s", code, out)
	}
	f.write(t, f.base, doctorTimerTOML+"\n"+weekly+"enabled = false\n")
	_, out := f.run(t, doctorOpts{dryRun: true})
	wantIn(t, out, "installed, turned off: ", "fix: doctor removes the recur job weekly in a terminal, or with --yes")
	_, out = f.runWith(t, doctorOpts{}, "\r")
	wantIn(t, out, "Remove the recur job weekly? [Y/n]")
	if strings.Contains(out, "Remove the timer?") {
		t.Errorf("asks to remove the timer:\n%s", out)
	}
}

func TestDoctorNoTerminalChangesNothing(t *testing.T) {
	f := newDoctorFixture(t, doctorTimerTOML)
	code, out := f.run(t, doctorOpts{})
	if code != 1 {
		t.Errorf("code = %d", code)
	}
	wantIn(t, out, "fix: doctor installs the timer in a terminal, or with --yes", "run `recall config doctor` in a terminal")
	if _, err := os.Stat(f.tab); err == nil {
		t.Error("doctor without a terminal wrote the crontab")
	}
}

func TestDoctorAsksBeforeTheTimer(t *testing.T) {
	f := newDoctorFixture(t, doctorTimerTOML)
	if code, _ := f.runWith(t, doctorOpts{}, "n\r"); code != 1 {
		t.Errorf("declined = %d", code)
	}
	if _, err := os.Stat(f.tab); err == nil {
		t.Error("a no wrote the crontab")
	}
	code, out := f.runWith(t, doctorOpts{}, "\r")
	if code != 0 {
		t.Errorf("default yes = %d:\n%s", code, out)
	}
	wantIn(t, out, "Install the timer? [Y/n]")
}

func TestDoctorContextNotInGit(t *testing.T) {
	f := newDoctorFixture(t, "[learn]\ntargets = [\"~/notes/AGENTS.md\"]\n")
	f.write(t, filepath.Join(f.home, "notes", "AGENTS.md"), "# Notes\n")
	_, out := f.run(t, doctorOpts{})
	wantIn(t, out, "- ~/notes/AGENTS.md: not in a git checkout, and review needs one", "fix: `git init ~/notes`, or if its git directory is elsewhere, set review.repos.<name>.path")
}

// dotfilesAt makes a repo whose git directory is dir and whose work tree is
// home, with no .git there.
func dotfilesAt(t *testing.T, home, dir string) {
	t.Helper()
	gitIn(t, home, "init", "-q", "--bare", dir)
	gitIn(t, home, "--git-dir", dir, "config", "core.bare", "false")
	gitIn(t, home, "--git-dir", dir, "--work-tree", home, "commit", "-q", "--allow-empty", "-m", "seed")
}

// trackingRepo makes a repo at dir that tracks main.go and go.mod; noIndex
// leaves it as a bare clone does.
func trackingRepo(t *testing.T, f *doctorFixture, dir string, noIndex bool) {
	t.Helper()
	dir = strings.Replace(dir, "~", f.home, 1)
	tree := t.TempDir()
	dotfilesAt(t, tree, dir)
	for _, name := range []string{"main.go", "go.mod"} {
		f.write(t, filepath.Join(tree, name), "x\n")
	}
	gitIn(t, tree, "--git-dir", dir, "--work-tree", tree, "add", "-A")
	gitIn(t, tree, "--git-dir", dir, "--work-tree", tree, "commit", "-q", "-m", "app")
	if noIndex {
		if err := os.Remove(filepath.Join(dir, "index")); err != nil {
			t.Fatal(err)
		}
	}
}

const dotfilesTOML = "[review.repos.dotfiles]\npath = \"~\"\ngit_dir = \"~/.dotfiles\"\n"

func TestDoctorSeparateGitDir(t *testing.T) {
	config := func(args ...string) func(*testing.T, *doctorFixture) {
		return func(t *testing.T, f *doctorFixture) {
			gitIn(t, f.home, append([]string{"--git-dir", filepath.Join(f.home, ".dotfiles"), "config"}, args...)...)
		}
	}
	inNotes := func(t *testing.T, f *doctorFixture) { gitIn(t, filepath.Join(f.home, "notes"), "init", "-q") }
	for _, tc := range []struct {
		name, toml string
		setup      []func(*testing.T, *doctorFixture)
		want       []string
	}{
		{name: "healthy"},
		{name: "bare", setup: []func(*testing.T, *doctorFixture){config("core.bare", "true")}},
		{name: "no work tree", toml: "[review.repos.x]\npath = \"~/gone\"\ngit_dir = \"~/.dotfiles\"\n",
			want: []string{"- review.repos.x.path: ~/gone isn't a directory", "fix: `recall config set review.repos.x.path <directory>`"}},
		{name: "no git dir", toml: "[review.repos.x]\npath = \"~/notes\"\ngit_dir = \"~/gone\"\n",
			want: []string{"- review.repos.x.git_dir: ~/gone isn't a directory", "fix: `recall config set review.repos.x.git_dir <directory>`"}},
		{name: "not a git dir", toml: "[review.repos.x]\npath = \"~/notes\"\ngit_dir = \"~/.config\"\n",
			want: []string{"- review.repos.x.git_dir: git can't use ~/.config: ", "not a git repository"}},
		{name: "unrelated repo", toml: "[review.repos.x]\npath = \"~/notes\"\ngit_dir = \"~/app.git\"\n",
			setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) { trackingRepo(t, f, "~/app.git", false) }},
			want: []string{"- review.repos.x.git_dir: ~/notes has none of the files ~/app.git tracks, so the two look unrelated",
				"fix: `recall config set review.repos.x.git_dir <directory>`"}},
		{name: "unrelated bare clone", toml: "[review.repos.x]\npath = \"~/notes\"\ngit_dir = \"~/app.git\"\n",
			setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) { trackingRepo(t, f, "~/app.git", true) }},
			want:  []string{"- review.repos.x.git_dir: ~/notes has none of the files ~/app.git tracks"}},
		{name: "one tracked file left", toml: "[review.repos.x]\npath = \"~/notes\"\ngit_dir = \"~/app.git\"\n",
			setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) {
				trackingRepo(t, f, "~/app.git", false)
				f.write(t, filepath.Join(f.home, "notes", "go.mod"), "module x\n")
			}}},
		{name: "git_dir unset", toml: "[review.repos.x]\npath = \"~/notes\"\n",
			setup: []func(*testing.T, *doctorFixture){inNotes}},
		{name: "git_dir unset, a .git file", toml: "[review.repos.x]\npath = \"~/notes\"\n",
			setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) {
				gitIn(t, f.home, "init", "-q", "--separate-git-dir", filepath.Join(f.home, "notes-git"), filepath.Join(f.home, "notes"))
			}}},
		{name: "git_dir is .git", toml: "[review.repos.x]\npath = \"~/notes\"\ngit_dir = \"~/notes/.git\"\n",
			setup: []func(*testing.T, *doctorFixture){inNotes}},
		{name: "git_dir unset, no .git", toml: "[review.repos.x]\npath = \"~/notes\"\n",
			want: []string{"- review.repos.x.path: ~/notes isn't a git checkout with its own .git: ",
				"fix: `git init ~/notes`, or `recall config set review.repos.x.git_dir <directory>` if its git directory is elsewhere"}},
		{name: "one tree twice", toml: "[review.repos.x]\npath = \"~/link\"\ngit_dir = \"~/.dotfiles\"\n",
			setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) {
				if err := os.Symlink(f.home, filepath.Join(f.home, "link")); err != nil {
					t.Fatal(err)
				}
			}},
			want: []string{"- review.repos.x.path: ~/link is the same directory as review.repos.dotfiles.path", "fix: keep one of the two tables"}},
		{name: "its own .git", setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) { gitIn(t, f.home, "init", "-q") }},
			want: []string{"- review.repos.dotfiles: ~ has its own .git, and recall uses ~/.dotfiles instead", "fix: remove review.repos.dotfiles.git_dir if ~/.git is the right one"}},
		{name: "a .git that points to it", setup: []func(*testing.T, *doctorFixture){func(t *testing.T, f *doctorFixture) {
			f.write(t, filepath.Join(f.home, ".git"), "gitdir: "+filepath.Join(f.home, ".dotfiles")+"\n")
		}}},
		{name: "another core.worktree", setup: []func(*testing.T, *doctorFixture){config("core.worktree", "../notes")},
			want: []string{"- review.repos.dotfiles: core.worktree in ~/.dotfiles is ~/notes, and recall uses ~", "fix: `recall config set review.repos.dotfiles.path ~/notes` if git is right"}},
		{name: "shared core.bare", setup: []func(*testing.T, *doctorFixture){config("core.bare", "true"), config("extensions.worktreeConfig", "true")},
			want: []string{"- review.repos.dotfiles: core.bare in ~/.dotfiles breaks linked worktrees",
				"fix: `git --git-dir ~/.dotfiles config --worktree core.bare true`, then `git config --file ~/.dotfiles/config --unset core.bare`"}},
		{name: "shared core.worktree", setup: []func(*testing.T, *doctorFixture){config("core.worktree", ".."), config("extensions.worktreeConfig", "true")},
			want: []string{"- review.repos.dotfiles: core.worktree in ~/.dotfiles breaks linked worktrees"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDoctorFixture(t, dotfilesTOML+tc.toml)
			dotfilesAt(t, f.home, filepath.Join(f.home, ".dotfiles"))
			if err := os.MkdirAll(filepath.Join(f.home, "notes"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, fn := range tc.setup {
				fn(t, f)
			}
			_, out := f.run(t, doctorOpts{})
			if n := strings.Count(out, "- review.repos."); (n == 0) != (tc.want == nil) || n > 1 {
				t.Errorf("%d findings:\n%s", n, out)
			}
			wantIn(t, out, tc.want...)
		})
	}
}

// A context file in a listed work tree is in a checkout.
func TestDoctorContextInSeparateGitDir(t *testing.T) {
	f := newDoctorFixture(t, "[learn]\ntargets = [\"~/notes/AGENTS.md\"]\n"+dotfilesTOML)
	f.write(t, filepath.Join(f.home, "notes", "AGENTS.md"), "# Notes\n")
	dotfilesAt(t, f.home, filepath.Join(f.home, ".dotfiles"))
	if _, out := f.run(t, doctorOpts{}); strings.Contains(out, "not in a git checkout") {
		t.Errorf("doctor missed the listed work tree:\n%s", out)
	}
}

func TestDoctorHostUnsetOnMacOS(t *testing.T) {
	f := newDoctorFixture(t, "")
	f.deps.goos = "darwin"
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 0 {
		t.Errorf("--yes = %d:\n%s", code, out)
	}
	wantIn(t, out, `host: unset, so it follows the macOS hostname, now "laptop-a"`, "fix: `recall config set host laptop-a`")
	c, err := config.Load(f.base)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("host"); v != "laptop-a" {
		t.Errorf("host = %v", v)
	}
	if code, out = f.run(t, doctorOpts{}); code != 0 {
		t.Errorf("second run = %d:\n%s", code, out)
	}
}

func TestDoctorHostDrift(t *testing.T) {
	f := newDoctorFixture(t, "")
	ctx := context.Background()
	for _, host := range []string{"laptop-b", "laptop-c"} {
		if err := f.st.PutIfAbsent(ctx, archive.Key("claude", host, archive.Week{Year: 2026, Num: 45}), strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	// No archive here yet: a joining machine, not a drift.
	if code, out := f.run(t, doctorOpts{}); code != 0 {
		t.Errorf("before any archive = %d:\n%s", code, out)
	}
	f.write(t, config.SyncStatePath(f.home), `{"started":"2026-11-16T12:00:00Z","steps":[{"step":"archive","result":"ok","time":"2026-11-16T12:00:00Z"}]}`)
	f.deps.goos = "darwin"
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 1 {
		t.Errorf("drift = %d", code)
	}
	wantIn(t, out, `the store holds no archive under "laptop-a"`, "the store holds archives from laptop-b, laptop-c",
		"fix: if one of those is this machine, `recall config set host <that name>`",
		"fix: `recall config set host <name>`, with this machine's name in the store, or laptop-a if it has none there")
	if c, _ := config.Load(f.base); c != nil {
		if _, ok := c.Get("host"); ok {
			t.Error("doctor wrote a host the store holds")
		}
	}
}

// An older release's hook stamp counts as this machine archiving.
func TestDoctorHostDriftAfterHookArchive(t *testing.T) {
	f := newDoctorFixture(t, "")
	if err := f.st.PutIfAbsent(context.Background(), archive.Key("claude", "laptop-b", archive.Week{Year: 2026, Num: 45}), strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	f.write(t, filepath.Join(hookStateDir(&archiveEnv{home: f.home}), "hook-archive.stamp"), "")
	if code, out := f.run(t, doctorOpts{}); code != 1 || !strings.Contains(out, `the store holds no archive under "laptop-a"`) {
		t.Errorf("drift after a hook archive = %d:\n%s", code, out)
	}
}

func TestDoctorWaitingObservations(t *testing.T) {
	f := newDoctorFixture(t, "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-example\"\n")
	path := filepath.Join(config.PendingDir(f.home), "analysis", "claude", "s1-abc.json")
	writeAt(t, path, "{}", statusNow.Add(-7*24*time.Hour))
	if code, out := f.run(t, doctorOpts{}); code != 0 {
		t.Errorf("7 days = %d:\n%s", code, out)
	}
	writeAt(t, path, "{}", statusNow.Add(-9*24*time.Hour))
	code, out := f.run(t, doctorOpts{})
	if code != 1 {
		t.Errorf("9 days = %d", code)
	}
	wantIn(t, out, "observations: 1 has waited since 2026-11-10 to upload", "fix: `recall sync` uploads them")
}

func TestDoctorGH(t *testing.T) {
	token := "ghp_" + strings.Repeat("Z9y8", 9)
	f := newDoctorFixture(t, "[learn]\nreview = \"pr\"\n")
	if code, out := f.run(t, doctorOpts{}); code != 0 {
		t.Errorf("signed in = %d:\n%s", code, out)
	}
	f.script(t, "gh", "echo 'Token: "+token+"'; echo 'token "+token+"' >&2; exit 1")
	code, out := f.run(t, doctorOpts{})
	if code != 1 {
		t.Errorf("signed out = %d", code)
	}
	wantIn(t, out, "proposals: learn.review is pr, and gh isn't signed in", "fix: `gh auth login`")
	if strings.Contains(out, token) || strings.Contains(out, "ghp_") {
		t.Errorf("doctor printed gh's token:\n%s", out)
	}
	os.Remove(filepath.Join(f.bin, "gh"))
	f.deps.gh = "gh-missing"
	_, out = f.run(t, doctorOpts{})
	wantIn(t, out, "gh isn't installed")
}

func TestDoctorRunnerCLI(t *testing.T) {
	f := newDoctorFixture(t, "")
	f.deps.lookPath = func(name string) (string, error) {
		if name == "claude" {
			return "", exec.ErrNotFound
		}
		return exec.LookPath(name)
	}
	_, out := f.run(t, doctorOpts{})
	wantIn(t, out, "runner: learn.runner is claude, and claude isn't on PATH", "fix: install claude")
}

func TestDoctorLint(t *testing.T) {
	f := newDoctorFixture(t, "[lint]\nignore = [\"~/kept/away.md\"]\n")
	ctxFile := filepath.Join(f.home, ".claude", "CLAUDE.md")
	body := "# Notes\n\n- See `~/gone/notes.md` first.\n- And `~/kept/away.md`.\n"
	f.write(t, ctxFile, body)
	_, out := f.run(t, doctorOpts{yes: true})

	// The same text recall lint prints.
	env, err := f.deps.newEnv(mustSettings(t, f))
	if err != nil {
		t.Fatal(err)
	}
	l, err := newLinter(context.Background(), env, nil)
	if err != nil {
		t.Fatal(err)
	}
	lf, err := l.Run([]string{ctxFile})
	if err != nil || len(lf) != 1 {
		t.Fatalf("lint = %v, %v", lf, err)
	}
	wantIn(t, out, "context files: 1 path or command is no longer here", "  "+lf[0].String()+"\n")
	if strings.Contains(out, "kept/away") {
		t.Errorf("doctor reported a path under lint.ignore:\n%s", out)
	}
	if got, _ := os.ReadFile(ctxFile); string(got) != body {
		t.Errorf("doctor edited the context file:\n%s", got)
	}
}

func mustSettings(t *testing.T, f *doctorFixture) *config.Settings {
	t.Helper()
	c, err := config.Load(f.base)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings(f.home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const doctorKeysTOML = `# my drop-in
[learn]
ledger = "~/old-ledger.json"
from_a_newer_recall = true
review = "branch"
`

func TestDoctorUnknownKeysDefaults(t *testing.T) {
	f := newDoctorFixture(t, "")
	drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
	f.write(t, drop, doctorKeysTOML)

	// Enter takes each default: yes for the removed key, no for the other.
	code, out := f.runWith(t, doctorOpts{}, "\r\r")
	if code != 1 {
		t.Errorf("code = %d:\n%s", code, out)
	}
	wantIn(t, out,
		`50-mine.toml:3: "learn.ledger" is a key recall removed in v0.5.0`,
		"the rule ledger is always",
		"Remove learn.ledger from ~/.config/recall/config.d/50-mine.toml? [Y/n]",
		`recall doesn't know the key "learn.from_a_newer_recall"`,
		"a newer recall may use this key; removing it here removes it for every machine that shares this file.",
		"Remove learn.from_a_newer_recall from ~/.config/recall/config.d/50-mine.toml? [y/N]",
	)
	got, _ := os.ReadFile(drop)
	if want := strings.Replace(doctorKeysTOML, "ledger = \"~/old-ledger.json\"\n", "", 1); string(got) != want {
		t.Errorf("drop-in =\n%s\nwant\n%s", got, want)
	}

	// An explicit yes removes the newer key, and nothing warns after.
	code, out = f.runWith(t, doctorOpts{}, "y\r")
	if code != 0 {
		t.Errorf("yes = %d:\n%s", code, out)
	}
	got, _ = os.ReadFile(drop)
	if string(got) != "# my drop-in\n[learn]\nreview = \"branch\"\n" {
		t.Errorf("drop-in = %q", got)
	}
	c, err := config.Load(f.base)
	if err != nil || len(c.Warnings()) != 0 {
		t.Errorf("warnings after: %v, %v", c.Warnings(), err)
	}
}

func TestDoctorYesRemovesOnlyRemovedKeys(t *testing.T) {
	f := newDoctorFixture(t, "")
	drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
	f.write(t, drop, doctorKeysTOML)
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 1 {
		t.Errorf("code = %d", code)
	}
	wantIn(t, out, "left alone: --yes never removes a key recall has never heard of")
	got, _ := os.ReadFile(drop)
	if strings.Contains(string(got), "ledger") || !strings.Contains(string(got), "from_a_newer_recall = true") {
		t.Errorf("drop-in =\n%s", got)
	}
}

// --yes removes an older init's [hooks] keys, table and all.
func TestDoctorYesRemovesHooks(t *testing.T) {
	f := newDoctorFixture(t, "")
	drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
	f.write(t, drop, "[learn]\nreview = \"branch\"\n\n[hooks]\nmap = true\narchive = true\nlearn_every = 7\n")
	_, out := f.run(t, doctorOpts{yes: true})
	wantIn(t, out, "recall config doctor deletes each [hooks] key")
	if got, _ := os.ReadFile(drop); strings.Contains(string(got), "hooks") || !strings.Contains(string(got), "review = \"branch\"") {
		t.Errorf("drop-in =\n%s", got)
	}
	c, err := config.Load(f.base)
	if err != nil || len(c.Warnings()) != 0 {
		t.Errorf("warnings after: %v, %v", c.Warnings(), err)
	}
}

func TestDoctorUnknownKeysDryRunAndByHand(t *testing.T) {
	f := newDoctorFixture(t, "")
	drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
	body := "[learn]\nledger = [\n  \"a\",\n]\n"
	f.write(t, drop, body)
	_, out := f.run(t, doctorOpts{dryRun: true})
	wantIn(t, out, `"learn.ledger" is a key recall removed in v0.5.0`, "fix: delete \"learn.ledger\" at ~/.config/recall/config.d/50-mine.toml:2 by hand: its value isn't on one line of its own")
	_, out = f.run(t, doctorOpts{yes: true})
	if strings.Contains(out, "fixed") {
		t.Errorf("doctor fixed a multi-line value:\n%s", out)
	}
	if got, _ := os.ReadFile(drop); string(got) != body {
		t.Errorf("drop-in changed:\n%s", got)
	}
}

func TestDoctorUnknownKeyInSetFileAndEmptiedTable(t *testing.T) {
	f := newDoctorFixture(t, "[newer]\nthing = 1\n")
	set := filepath.Join(filepath.Dir(f.base), "config.d", config.SetFile)
	f.write(t, set, "[learn]\nwindow_days = 30\n")
	code, out := f.runWith(t, doctorOpts{}, "y\r\r")
	if code != 0 {
		t.Errorf("code = %d:\n%s", code, out)
	}
	if got, _ := os.ReadFile(f.base); string(got) != "" {
		t.Errorf("base = %q, want the emptied table gone too", got)
	}
	if got, _ := os.ReadFile(set); strings.Contains(string(got), "window_days") {
		t.Errorf("set file = %s", got)
	}
	c, err := config.Load(f.base)
	if err != nil || len(c.Warnings()) != 0 {
		t.Errorf("warnings after: %v, %v", c.Warnings(), err)
	}
}

func TestConfigDoctorHelp(t *testing.T) {
	tempHome(t, "")
	code, out, _ := capture(t, "config", "doctor", "-h")
	if code != 0 || !strings.Contains(out, "recall config doctor [--yes] [--dry-run]") {
		t.Errorf("config doctor -h = %d, %q", code, out)
	}
	_, plain, _ := capture(t, "--help")
	if !strings.Contains(plain, "recall config show|get|set|doctor") {
		t.Errorf("--help lacks config doctor:\n%s", plain)
	}
}

// A finding --yes can fix gets the --yes hint; one it can't doesn't.
func TestDoctorNoTerminalHint(t *testing.T) {
	f := newDoctorFixture(t, doctorTimerTOML)
	_, out := f.run(t, doctorOpts{})
	wantIn(t, out, "run `recall config doctor` in a terminal to apply the fixes it can, or pass --yes\n")

	f = newDoctorFixture(t, "[learn]\nfrom_a_newer_recall = true\n")
	_, out = f.run(t, doctorOpts{})
	wantIn(t, out, "run `recall config doctor` in a terminal to apply the fixes it can\n")
	if strings.Contains(out, "--yes") {
		t.Errorf("--yes hinted for a key it leaves:\n%s", out)
	}

	f = newDoctorFixture(t, "[learn]\ntargets = [\"~/notes/AGENTS.md\"]\n")
	_, out = f.run(t, doctorOpts{})
	if strings.Contains(out, "in a terminal") || strings.Contains(out, "--yes") {
		t.Errorf("hinted at fixes doctor can't apply:\n%s", out)
	}
}

// Ctrl-C or end of input stops the run; nothing after it is applied.
func TestDoctorInterruptStops(t *testing.T) {
	for _, tc := range []struct {
		keys string
		code int
	}{{"\x03\r\r", 130}, {"", 1}} {
		f := newDoctorFixture(t, doctorTimerTOML)
		drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
		f.write(t, drop, doctorKeysTOML)
		code, out := f.runWith(t, doctorOpts{}, tc.keys)
		if code != tc.code {
			t.Errorf("keys %q: code = %d, want %d:\n%s", tc.keys, code, tc.code, out)
		}
		if got, _ := os.ReadFile(drop); string(got) != doctorKeysTOML {
			t.Errorf("keys %q: drop-in changed:\n%s", tc.keys, got)
		}
		if _, err := os.Stat(f.tab); err == nil {
			t.Errorf("keys %q: crontab written", tc.keys)
		}
		if strings.Contains(out, "timer:") {
			t.Errorf("keys %q: doctor went on after the stop:\n%s", tc.keys, out)
		}
	}
}

// On macOS an unread store means drift went unchecked, so host isn't pinned.
func TestDoctorNoHostPinWithoutTheStore(t *testing.T) {
	f := newDoctorFixture(t, "")
	f.deps.goos = "darwin"
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) {
		return nil, errors.New("no credentials")
	}
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 1 {
		t.Errorf("code = %d", code)
	}
	wantIn(t, out, "store: unreachable: no credentials", "host: unset", "fix: `recall config set host laptop-a`")
	if strings.Contains(out, "fixed") {
		t.Errorf("doctor pinned host:\n%s", out)
	}
	if c, _ := config.Load(f.base); c != nil {
		if _, ok := c.Get("host"); ok {
			t.Error("host written")
		}
	}
}

// A table header a yes empties goes with that yes, unless comments sit
// under it; a no leaves both.
func TestDoctorEmptiedTableHeader(t *testing.T) {
	const body = "host = \"laptop-a\"\n\n[newer]\n# why newer\nthing = 1\n"
	f := newDoctorFixture(t, body)
	code, out := f.runWith(t, doctorOpts{}, "n\r")
	if got, _ := os.ReadFile(f.base); string(got) != body || code != 1 {
		t.Errorf("no = %d, file %q:\n%s", code, got, out)
	}

	code, out = f.runWith(t, doctorOpts{}, "y\r")
	if code != 1 {
		t.Errorf("yes = %d:\n%s", code, out)
	}
	wantIn(t, out, "left the [newer] header at ~/.config/recall/config.toml:3: comment lines sit under")
	if got, _ := os.ReadFile(f.base); string(got) != "host = \"laptop-a\"\n\n[newer]\n# why newer\n" {
		t.Errorf("file = %q", got)
	}
	if strings.Count(out, "Remove ") != 1 {
		t.Errorf("asked about the header separately:\n%s", out)
	}
}

// --dry-run in a terminal asks nothing and leaves every file alone.
func TestDoctorDryRunInATerminal(t *testing.T) {
	f := newDoctorFixture(t, doctorTimerTOML+"[newer]\nthing = 1\n")
	drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
	f.write(t, drop, doctorKeysTOML)
	set := filepath.Join(filepath.Dir(f.base), "config.d", config.SetFile)
	f.write(t, set, "[learn]\nwindow_days = 30\n")
	f.deps.goos = "darwin"
	before := map[string]string{}
	for _, p := range []string{f.base, drop, set} {
		b, _ := os.ReadFile(p)
		before[p] = string(b)
	}
	code, out := f.runWith(t, doctorOpts{dryRun: true}, "y\ry\ry\ry\ry\ry\r")
	if code != 1 || strings.Contains(out, "[Y/n]") || strings.Contains(out, "[y/N]") {
		t.Errorf("dry run = %d, asked:\n%s", code, out)
	}
	for p, want := range before {
		if got, _ := os.ReadFile(p); string(got) != want {
			t.Errorf("%s changed:\n%s", p, got)
		}
	}
	if _, err := os.Stat(f.tab); err == nil {
		t.Error("crontab written")
	}
}

// The same key in two files: the later one shows first, and once it goes
// the earlier one does.
func TestDoctorSameKeyInTwoFiles(t *testing.T) {
	f := newDoctorFixture(t, "[learn]\nledger = \"~/a.json\"\n")
	drop := filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml")
	f.write(t, drop, "[learn]\nledger = \"~/b.json\"\n")
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 0 {
		t.Errorf("code = %d:\n%s", code, out)
	}
	first := strings.Index(out, `50-mine.toml:2: "learn.ledger"`)
	second := strings.Index(out, `config.toml:2: "learn.ledger"`)
	if first < 0 || second < first {
		t.Errorf("want the drop-in's key, then the base's:\n%s", out)
	}
	for _, p := range []string{f.base, drop} {
		if got, _ := os.ReadFile(p); strings.Contains(string(got), "ledger") {
			t.Errorf("%s still sets ledger: %s", p, got)
		}
	}
	c, err := config.Load(f.base)
	if err != nil || len(c.Warnings()) != 0 {
		t.Errorf("warnings after: %v, %v", c.Warnings(), err)
	}
}

// A runner CLI on PATH that recur.env's PATH leaves out is a finding; one
// on recur.env's PATH isn't.
func TestDoctorRunnerOffTimerPath(t *testing.T) {
	empty := t.TempDir()
	f := newDoctorFixture(t, "[recur]\nenv = [\"PATH="+empty+"\"]\n\n"+doctorTimerTOML)
	_, out := f.run(t, doctorOpts{})
	wantIn(t, out, "runner: the timer's PATH in recur.env leaves out "+f.bin+", where claude is",
		"fix: add "+f.bin+" to the PATH in recur.env")
	f = newDoctorFixture(t, "")
	f.write(t, f.base, "[recur]\nenv = [\"PATH="+empty+":"+f.bin+"\"]\n\n"+doctorTimerTOML)
	if _, out := f.run(t, doctorOpts{}); strings.Contains(out, "timer's PATH") {
		t.Errorf("doctor flagged a kept directory:\n%s", out)
	}
}

// The timer's PATH is the one the scheduler runs with: the last PATH in
// recur.env, as recur run takes it; $PATH as the scheduler's default, not
// the shell's; another variable's entry unchecked; and a relative entry
// under home.
func TestTimerPATHAsTheSchedulerRuns(t *testing.T) {
	t.Setenv("PATH", "/shell/bin:/usr/bin")
	t.Setenv("MYBIN", "/my/bin")
	home := "/home/you"
	for name, tc := range map[string]struct {
		env  []string
		want string
		set  bool
	}{
		"last PATH wins": {[]string{"PATH=/first", "PATH=/last"}, "/last", true},
		"$PATH":          {[]string{"PATH=/a:$PATH"}, "/a:/usr/bin:/bin", true},
		"other var":      {[]string{"PATH=$MYBIN:/b"}, "/b", true},
		"relative":       {[]string{"PATH=bin:~/x:$HOME/y"}, "/home/you/bin:/home/you/x:/home/you/y", true},
		"no PATH":        {[]string{"LANG=C"}, "/usr/bin:/bin", false},
	} {
		s := &config.Settings{Recur: config.RecurSettings{Env: tc.env}}
		dirs, set := timerPATH(s, home, "cron")
		if got := strings.Join(dirs, ":"); got != tc.want || set != tc.set {
			t.Errorf("%s: %s, %v; want %s, %v", name, got, set, tc.want, tc.set)
		}
	}
	if got := recur.DefaultPATH("launchd"); got != "/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Errorf("launchd default = %s", got)
	}
}

// Only a job that runs the runner is checked: an archive-only job gets no
// runner finding, and with no PATH in recur.env the scheduler's default is
// checked.
func TestDoctorRunnerTimerJobs(t *testing.T) {
	empty := t.TempDir()
	archive := "[recur.jobs.weekly]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n"
	f := newDoctorFixture(t, "[recur]\nenv = [\"PATH="+empty+"\"]\n\n"+archive)
	if _, out := f.run(t, doctorOpts{}); strings.Contains(out, "runner:") {
		t.Errorf("an archive-only job got a runner finding:\n%s", out)
	}
	f = newDoctorFixture(t, doctorTimerTOML)
	schedulerPATH = func(string) string { return empty }
	_, out := f.run(t, doctorOpts{})
	wantIn(t, out, "runner: recur.env sets no PATH, and the scheduler's default, "+empty+", leaves out "+f.bin+", where claude is",
		"fix: add PATH="+f.bin+":"+empty+" to recur.env")
}

// renamedDrop is the reviewer's repro: three renamed keys in init's drop-in.
const renamedDrop = "[learn]\nmap_model = \"haiku\"\nreduce_effort = \"high\"\nmap_workers = 2\n"

func (f *doctorFixture) setFile() string {
	return filepath.Join(filepath.Dir(f.base), "config.d", config.SetFile)
}

// A renamed key in the drop-in moves to its new name with its value.
func TestDoctorMovesRenamedKeys(t *testing.T) {
	f := newDoctorFixture(t, "")
	f.write(t, f.setFile(), renamedDrop)
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 0 {
		t.Errorf("code = %d:\n%s", code, out)
	}
	wantIn(t, out, `"learn.map_model" is a key recall renamed to "learn.observe_model" in v0.5.0`, "moves learn.map_model to learn.observe_model", "moves learn.reduce_effort to learn.propose_effort", "moves learn.map_workers to learn.observe_workers")
	c, err := config.Load(f.base)
	if err != nil || len(c.Warnings()) != 0 {
		t.Fatalf("after: %v, %v", c.Warnings(), err)
	}
	s, err := c.Settings(f.home, "laptop-a")
	if err != nil || s.Learn.ObserveModel != "haiku" || s.Learn.ProposeEffort != "high" || s.Learn.ObserveWorkers != 2 {
		t.Errorf("settings %+v, %v", s.Learn, err)
	}
	if o, _ := c.Origin("learn.observe_model"); o.File != f.setFile() {
		t.Errorf("observe_model landed in %s", o.File)
	}
}

// With the new key already set, doctor deletes the old one and says the
// new value wins.
func TestDoctorRenamedKeyAlreadySet(t *testing.T) {
	f := newDoctorFixture(t, "")
	f.write(t, f.setFile(), renamedDrop+"observe_model = \"opus\"\n")
	_, out := f.run(t, doctorOpts{yes: true})
	wantIn(t, out, `learn.observe_model = "opus" is set and wins`)
	c, _ := config.Load(f.base)
	s, err := c.Settings(f.home, "laptop-a")
	if err != nil || s.Learn.ObserveModel != "opus" || s.Learn.ProposeEffort != "high" {
		t.Errorf("settings %+v, %v", s.Learn, err)
	}
	for _, w := range c.Warnings() {
		t.Errorf("left %s", w)
	}
}

// With the new key set in the drop-in, a renamed key in a shared file is
// deleted by hand, and the shared file stays as it is.
func TestDoctorRenamedKeySetElsewhereKeepsSharedFile(t *testing.T) {
	f := newDoctorFixture(t, renamedDrop)
	f.write(t, f.setFile(), "[learn]\nobserve_model = \"opus\"\n")
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 1 {
		t.Errorf("code = %d:\n%s", code, out)
	}
	wantIn(t, out, `learn.observe_model = "opus" is set and wins`,
		"fix: delete learn.map_model from ~/.config/recall/config.toml by hand; learn.observe_model is set")
	if got, _ := os.ReadFile(f.base); string(got) != renamedDrop {
		t.Errorf("config.toml changed:\n%s", got)
	}
}

// A renamed key in a file recall config set doesn't write is moved by
// hand: doctor prints the move and deletes nothing.
func TestDoctorRenamedKeyInSharedFile(t *testing.T) {
	f := newDoctorFixture(t, renamedDrop)
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 1 {
		t.Errorf("code = %d:\n%s", code, out)
	}
	wantIn(t, out, `fix: move it by hand: in ~/.config/recall/config.toml, set learn.observe_model = "haiku" and delete learn.map_model`,
		`set learn.observe_workers = 2 and delete learn.map_workers`)
	if got, _ := os.ReadFile(f.base); string(got) != renamedDrop {
		t.Errorf("config.toml changed:\n%s", got)
	}
	if _, err := os.Stat(f.setFile()); err == nil {
		t.Error("doctor wrote the drop-in")
	}
}

// renames is each renamed key the matrix sets, by its new name.
var renames = [][2]string{{"map_model", "observe_model"}, {"reduce_effort", "propose_effort"}, {"map_workers", "observe_workers"}}

// renamedWinners is the value each new name takes when every file is read
// in rank order and an old name counts as its new one; in one file, the
// new name wins.
func renamedWinners(t *testing.T, files []string) map[string]any {
	t.Helper()
	won := map[string]any{}
	for _, p := range files {
		data, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var tree struct{ Learn map[string]any }
		if err := toml.Unmarshal(data, &tree); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		for _, r := range renames {
			if v, ok := tree.Learn[r[0]]; ok {
				won[r[1]] = v
			}
			if v, ok := tree.Learn[r[1]]; ok {
				won[r[1]] = v
			}
		}
	}
	return won
}

// For each place the old and new names sit, in each mode, doctor changes
// only the drop-in (or deletes an old key beside its new name), and every
// new name keeps the value that won before.
func TestDoctorRenameMatrix(t *testing.T) {
	ids := []string{"drop", "base", "team", "late"}
	modes := []struct {
		name string
		o    doctorOpts
		keys string
	}{
		{"enter", doctorOpts{}, strings.Repeat("\r", 20)},
		{"yes", doctorOpts{yes: true}, ""},
		{"dry-run", doctorOpts{dryRun: true}, ""},
	}
	for _, old := range ids {
		for _, now := range append([]string{""}, ids...) {
			for _, m := range modes {
				t.Run(fmt.Sprintf("old=%s/new=%s/%s", old, now, m.name), func(t *testing.T) {
					f := newDoctorFixture(t, "")
					dir := filepath.Join(filepath.Dir(f.base), "config.d")
					paths := map[string]string{
						"base": f.base,
						"team": filepath.Join(dir, "50-team.toml"),
						"drop": f.setFile(),
						"late": filepath.Join(dir, "95-late.toml"),
					}
					ranked := []string{paths["base"], paths["team"], paths["drop"], paths["late"]}
					body := map[string]string{old: "[learn]\nmap_model = \"haiku\"\nreduce_effort = \"high\"\nmap_workers = 3\n"}
					if now != "" {
						if body[now] == "" {
							body[now] = "[learn]\n"
						}
						body[now] += "observe_model = \"opus\"\n"
					}
					for id, b := range body {
						f.write(t, paths[id], b)
					}
					want := renamedWinners(t, ranked)
					var out string
					if m.keys != "" {
						_, out = f.runWith(t, m.o, m.keys)
					} else {
						_, out = f.run(t, m.o)
					}
					for id, b := range body {
						got, _ := os.ReadFile(paths[id])
						if string(got) == b {
							continue
						}
						if m.o.dryRun || (id != "drop" && !(id == old && id == now)) {
							t.Errorf("doctor changed %s:\n%s\noutput:\n%s", id, got, out)
						}
					}
					if _, err := os.Stat(paths["drop"]); body["drop"] == "" && err == nil && m.o.dryRun {
						t.Errorf("dry run wrote the drop-in")
					}
					rank := map[string]int{"base": 0, "team": 1, "drop": 2, "late": 3}
					if old != "drop" && now != "" && rank[old] > rank[now] && !m.o.dryRun {
						wantIn(t, out, `set learn.observe_model = "haiku" and delete learn.map_model`)
					}
					if got := renamedWinners(t, ranked); fmt.Sprint(got) != fmt.Sprint(want) {
						t.Errorf("winners = %v, want %v\noutput:\n%s", got, want, out)
					}
				})
			}
		}
	}
}

// On a shared store, step jobs without `recall sync` leave the upload
// unrun; on fs, or with a sync job, nothing is reported.
func TestDoctorUpload(t *testing.T) {
	s3 := "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-example\"\n"
	steps := "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive-chats run\"\n" +
		"[recur.jobs.learn]\nschedule = \"0 10 * * 1\"\ncommand = \"recall learn run\"\n"
	sync := "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n"
	_, out := newDoctorFixture(t, s3+steps).run(t, doctorOpts{dryRun: true})
	wantIn(t, out, "upload: the recur jobs archive-chats and learn run loop steps, and no recur job runs `recall sync`",
		"fix: `recall init` offers the timer")
	for name, toml := range map[string]string{"fs": steps, "sync job": s3 + sync} {
		if _, out := newDoctorFixture(t, toml).run(t, doctorOpts{dryRun: true}); strings.Contains(out, "upload:") {
			t.Errorf("%s: doctor reports the upload:\n%s", name, out)
		}
	}
}
