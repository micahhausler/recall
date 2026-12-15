package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/store"
)

// setKeys reads back what init wrote to its drop-in.
func setKeys(t *testing.T, home string) *config.Settings {
	t.Helper()
	c, err := config.Load(config.DefaultBase(home))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Each non-default answer sets its key: a pull request with gh signed
// in, no timer, and no observe now.
func TestInitAnswersSetKeys(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGH(t, true)
	out := h.runInit(t, enter+"2"+enter+"2"+enter+"5"+enter+enter)
	s := setKeys(t, h.home)
	if s.Learn.Review != "pr" || s.Store.Kind != "fs" || len(s.Recur.Jobs) != 0 {
		t.Errorf("review %q, store %q, jobs %v:\n%s", s.Learn.Review, s.Store.Kind, s.Recur.Jobs, out)
	}
	if tab, _ := os.ReadFile(h.tab); strings.Contains(string(tab), "recall-sync") {
		t.Errorf("a no installed the timer: %s", tab)
	}
	if h.runner.maps != 0 {
		t.Errorf("observed %d with no to question 5", h.runner.maps)
	}
	if !strings.Contains(out, "Run `recall sync` each week") {
		t.Errorf("no by-hand hint:\n%s", out)
	}
}

// With gh not signed in, a pull request can't be picked, and says why.
func TestInitPullRequestNeedsGH(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, enter+"2"+enter+enter+enter+"5"+enter+enter)
	for _, want := range []string{"(unavailable: gh isn't signed in", "a pull request on each repo's remote is unavailable: gh isn't signed in"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if s := setKeys(t, h.home); s.Learn.Review != "branch" {
		t.Errorf("review = %q", s.Learn.Review)
	}
}

// A config that sets learn.review isn't asked question 2, and keeps it.
func TestInitSkipsSetQuestion(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nreview = \"pr\"\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter)
	if strings.Contains(out, "How do you want to review") || !strings.Contains(out, `kept: learn.review = "pr", as configured`) {
		t.Errorf("asked, or didn't say kept:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Learn.Review != "pr" {
		t.Errorf("review = %q", s.Learn.Review)
	}
}

// The repos the sessions ran in rank by session count, none checked, and
// typing filters the list.
func TestInitRepos(t *testing.T) {
	h := newInitHome(t, nil)
	for name, n := range map[string]int{"alpha": 5, "beta": 2, "gamma": 0} {
		dir := filepath.Join(h.home, "src", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitIn(t, dir, "init", "-q")
		for i := 0; i < n; i++ {
			writeInitSession(t, h.home, name+string(rune('0'+i)), "run go vet before you say it's done", dir, time.Duration(i+1)*time.Hour*24)
		}
	}
	out := h.runInit(t, enter+enter+"bet "+enter+enter+"5"+enter+enter)
	a, b := strings.Index(out, "[ ] ~/src/alpha  5 sessions"), strings.Index(out, "[ ] ~/src/beta  2 sessions")
	if a < 0 || b < a || strings.Contains(out, "~/src/gamma") {
		t.Errorf("ranking: alpha at %d, beta at %d:\n%s", a, b, out)
	}
	if !strings.Contains(out, "may be read by others") || !strings.Contains(out, "filter: bet\n> [ ] ~/src/beta") {
		t.Errorf("no warning, or no filter:\n%s", out)
	}
	if s := setKeys(t, h.home); strings.Join(s.Learn.Repos, ",") != filepath.Join(h.home, "src", "beta") {
		t.Errorf("learn.repos = %v", s.Learn.Repos)
	}
}

// init's question ranks a checkout with a separate git directory, and its
// summary says the context file there is in one.
func TestInitReposSeparateGitDir(t *testing.T) {
	h := newInitHome(t, nil)
	dir := filepath.Join(h.home, "src", "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dotfilesAt(t, dir, dir+"-git")
	writeInitSession(t, h.home, "a1", "run go vet before you say it's done", dir, 24*time.Hour)
	dot := filepath.Join(h.home, ".claude")
	if err := os.Rename(filepath.Join(dot, ".git"), dot+"-git"); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, h.home, "[review.repos.alpha]\npath = \"~/src/alpha\"\ngit_dir = \"~/src/alpha-git\"\n"+
		"[review.repos.rules]\npath = \"~/.claude\"\ngit_dir = \"~/.claude-git\"\n")
	out := h.runInit(t, enter+enter+enter+enter+"5"+enter+enter, "--reconfigure")
	if !strings.Contains(out, "[ ] ~/src/alpha  1 session") {
		t.Errorf("the repo isn't offered:\n%s", out)
	}
	if !strings.Contains(out, "~/.claude/CLAUDE.md: in the git checkout ~/.claude") {
		t.Errorf("the summary misses the context file's checkout:\n%s", out)
	}
}

// A yes to "Run automatically?" installs one crontab line.
func TestInitInstallsTimer(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	tab, err := os.ReadFile(h.tab)
	if err != nil {
		t.Fatalf("no crontab: %v\n%s", err, out)
	}
	if n := strings.Count(string(tab), " recur run "); n != 1 || !strings.Contains(string(tab), "0 12 * * 1 ") || !strings.Contains(string(tab), "recur run recall-sync") {
		t.Errorf("crontab:\n%s", tab)
	}
	s := setKeys(t, h.home)
	if j := s.Recur.Jobs[config.SyncJob]; j.Command != "recall sync" || len(s.Recur.Env) != 1 || !strings.HasPrefix(s.Recur.Env[0], "PATH=") {
		t.Errorf("job %+v, env %v", j, s.Recur.Env)
	}
}

// An archive-only recur job runs part of the loop, so init still asks and
// the timer replaces the job.
func TestInitArchiveOnlyJobAsksForTimer(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n")
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	for _, want := range []string{"Run automatically?", "turns off archive-chats, which it replaces", "turn off the recur job archive-chats"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	s := setKeys(t, h.home)
	if _, ok := s.Recur.Jobs[config.SyncJob]; !ok {
		t.Errorf("no %s job: %v", config.SyncJob, s.Recur.Jobs)
	}
}

// --reconfigure asks everything again and writes only the set drop-in.
func TestInitReconfigure(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nreview = \"branch\"\n")
	h.runInit(t, enter+enter+"5"+enter+enter)
	cfg := filepath.Join(h.home, ".config", "recall")
	before := snapshot(t, cfg)
	h.setGH(t, true)
	out := h.runInit(t, enter+"2"+enter+"2"+enter+"5"+enter+enter, "--reconfigure")
	for _, q := range []string{"Will this machine", "How do you want", "Run automatically?"} {
		if !strings.Contains(out, q) {
			t.Errorf("--reconfigure didn't ask %q:\n%s", q, out)
		}
	}
	for _, want := range []string{"your crontab: removes the line for the timer", "then `recall config doctor`, which puts back the timer when you say yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("a no on --reconfigure doesn't say %q:\n%s", want, out)
		}
	}
	if tab, _ := os.ReadFile(h.tab); strings.Contains(string(tab), "recall-sync") {
		t.Errorf("the timer is still installed:\n%s", tab)
	}
	var got []string
	for _, p := range changed(before, snapshot(t, cfg)) {
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			got = append(got, p)
		}
	}
	if len(got) != 1 || filepath.Base(got[0]) != config.SetFile {
		t.Errorf("--reconfigure changed %v", got)
	}
	s := setKeys(t, h.home)
	if s.Learn.Review != "pr" || len(s.Recur.Jobs) != 0 {
		t.Errorf("review %q, jobs %v", s.Learn.Review, s.Recur.Jobs)
	}
}

// With no AWS profile to resolve, both S3 answers stop and write nothing.
func TestInitS3AnswersStopWithoutAWS(t *testing.T) {
	for _, answer := range []string{"2", "3"} {
		h := newInitHome(t, vetSessions)
		before := snapshot(t, h.home)
		code, out, _ := h.runInitCode(t, true, answer+enter)
		if code == 0 || !strings.Contains(out, "doesn't load: no AWS in tests; nothing changed.") {
			t.Errorf("answer %s exited %d:\n%s", answer, code, out)
		}
		if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
			t.Errorf("answer %s wrote %v", answer, got)
		}
	}
}

// The summary says proposals go out now, and not for the next sync.
func TestInitSummaryProposalsNow(t *testing.T) {
	h := newInitHome(t, vetSessions)
	_, out, _ := h.runInitCode(t, true, enter+enter+enter+enter+enter, "--dry-run")
	summary := out[strings.Index(out, "recall init on "):]
	checkGolden(t, "init-summary-propose-now.golden", summary)
	_, out, _ = h.runInitCode(t, true, enter+enter+enter+enter+"2"+enter, "--dry-run")
	if strings.Contains(out, "proposals will be sent") || strings.Contains(out, "a review branch") {
		t.Errorf("next sync says proposals go now:\n%s", out)
	}
}

// --claim moves another machine's claim here on a yes, after naming it
// and what moves; on the holder it changes nothing.
func TestInitClaim(t *testing.T) {
	h := newInitHome(t, nil)
	claimStore(t, h.home, "laptop-b")
	claim := func() string {
		data, _ := os.ReadFile(filepath.Join(h.home, "recall-store", "learn", "reducer"))
		return string(data)
	}
	if code, _, errText := h.runInitCode(t, false, "", "--claim"); code == 0 || !strings.Contains(errText, "in a terminal") {
		t.Errorf("no terminal exited %d: %s", code, errText)
	}
	out := h.runInit(t, "n"+enter, "--claim")
	for _, want := range []string{"laptop-b is this store's proposing machine; this machine is laptop-a",
		"this machine's timer proposes and runs the configured imports, and laptop-b stops doing both",
		"fetches everything again", "Move the claim from laptop-b to laptop-a? [y/N] "} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if claim() != "laptop-b\n" {
		t.Errorf("a no moved the claim: %q", claim())
	}
	out = h.runInit(t, "y"+enter, "--claim")
	if claim() != "laptop-a\n" || !strings.Contains(out, "claim: moved from laptop-b to laptop-a") {
		t.Errorf("claim %q:\n%s", claim(), out)
	}
	before := snapshot(t, h.home)
	if out := h.runInit(t, "", "--claim"); !strings.Contains(out, "already this store's proposing machine; nothing changed") {
		t.Errorf("holder:\n%s", out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--claim on the holder wrote %v", got)
	}
}

// sharedStore backs the "sharedtest" kind, a shared store with no network.
var sharedStore = store.NewMem()

// racingStore loses the claim to laptop-b between init's read and write.
type racingStore struct{ *store.Mem }

func (r racingStore) PutIfAbsent(ctx context.Context, key string, rd io.Reader) error {
	if key == store.ReducerKey {
		_ = r.Mem.PutIfAbsent(ctx, key, strings.NewReader("laptop-b\n"))
	}
	return r.Mem.PutIfAbsent(ctx, key, rd)
}

var raceStore = store.NewMem()

func init() {
	store.Register("sharedtest", func(context.Context, config.StoreSettings) (store.Store, error) { return sharedStore, nil })
	store.Register("racetest", func(context.Context, config.StoreSettings) (store.Store, error) { return racingStore{raceStore}, nil })
}

// --reconfigure with Enter keeps a configured shared store.
func TestInitReconfigureKeepsSharedStore(t *testing.T) {
	sharedStore = store.NewMem()
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[store]\nkind = \"sharedtest\"\n")
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter, "--reconfigure")
	if !strings.Contains(out, "Answer [2]: ") || !strings.Contains(out, `kept: store.kind = "sharedtest", as configured`) {
		t.Errorf("q1's default isn't the configured store:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Store.Kind != "sharedtest" {
		t.Errorf("store.kind = %q", s.Store.Kind)
	}
	// The other shared answer asks for a profile, and stops here with no AWS.
	if code, out, _ := h.runInitCode(t, true, "3"+enter, "--reconfigure"); code == 0 || !strings.Contains(out, "no AWS in tests; nothing changed") {
		t.Errorf("join answer exited %d:\n%s", code, out)
	}
}

// A yes on --reconfigure turns an old per-step job off and installs the
// timer in its place, and the summary says so.
func TestInitReconfigureReplacesStepJob(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nreview = \"branch\"\n[recur.jobs.recall-map]\nschedule = \"0 */6 * * *\"\ncommand = \"recall observe --idle 6h\"\n")
	self, _ := os.Executable()
	if _, err := recurMain("sync", nil, true, "cron", self); err != nil {
		t.Fatal(err)
	}
	if tab, _ := os.ReadFile(h.tab); !strings.Contains(string(tab), "recur run recall-map") {
		t.Fatalf("old job not installed: %s", tab)
	}
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter, "--reconfigure")
	for _, want := range []string{"turns off recall-map, which it replaces", "turn off the recur job recall-map",
		"your crontab: removes the line for the recur job recall-map", "your crontab: adds the line for the timer",
		"then `recall config doctor`, which removes the timer and puts back recall-map when you say yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	tab, _ := os.ReadFile(h.tab)
	if strings.Contains(string(tab), "recall-map") || strings.Count(string(tab), "recur run recall-sync") != 1 {
		t.Errorf("crontab:\n%s", tab)
	}
}

// A no on --reconfigure turns the old step job off too.
func TestInitReconfigureNoTurnsOffStepJob(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nreview = \"branch\"\n[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n")
	self, _ := os.Executable()
	if _, err := recurMain("sync", nil, true, "cron", self); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enter+enter+"2"+enter+"5"+enter+enter, "--reconfigure")
	for _, want := range []string{"no: I'll run `recall sync` myself, and turn off archive-chats", "turn off the recur job archive-chats"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if s := setKeys(t, h.home); len(s.Recur.Jobs) != 0 {
		t.Errorf("jobs still on: %v", s.Recur.Jobs)
	}
	if tab, _ := os.ReadFile(h.tab); strings.Contains(string(tab), "recur run") {
		t.Errorf("crontab:\n%s", tab)
	}
}

// With the timer off, Enter on --reconfigure keeps step jobs that run
// only part of the loop, so it never leaves nothing running.
func TestInitReconfigureDefaultNoKeepsPartialJobs(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nreview = \"branch\"\n[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n"+
		"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\nenabled = false\n")
	self, _ := os.Executable()
	if _, err := recurMain("sync", nil, true, "cron", self); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter, "--reconfigure")
	if !strings.Contains(out, "2. no: keep archive-chats, and I'll run `recall sync` myself") || strings.Contains(out, "turn off the recur job archive-chats") {
		t.Errorf("Enter doesn't keep archive-chats:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Recur.Jobs["archive-chats"].Command == "" {
		t.Errorf("jobs = %v", s.Recur.Jobs)
	}
	if tab, _ := os.ReadFile(h.tab); !strings.Contains(string(tab), "recur run archive-chats") {
		t.Errorf("crontab:\n%s", tab)
	}
}

// A no on --reconfigure keeps jobs that already run the whole loop, and
// is the default once the timer is off.
func TestInitReconfigureNoKeepsLoopJobs(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nreview = \"branch\"\n[recur.jobs.loop]\nschedule = \"0 */6 * * *\"\ncommand = \"recall archive; recall observe --idle 6h; recall propose\"\n"+
		"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\nenabled = false\n")
	self, _ := os.Executable()
	if _, err := recurMain("sync", nil, true, "cron", self); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter, "--reconfigure")
	for _, want := range []string{"no: keep loop, which already runs every step", "turns off loop, which it replaces"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "turn off the recur job loop") {
		t.Errorf("a no plans turning loop off:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Recur.Jobs["loop"].Command == "" || len(s.Recur.Jobs) != 1 {
		t.Errorf("jobs = %v", s.Recur.Jobs)
	}
	if tab, _ := os.ReadFile(h.tab); !strings.Contains(string(tab), "recur run loop") || strings.Contains(string(tab), "recur run recall-sync") {
		t.Errorf("crontab:\n%s", tab)
	}
}

// --claim reads only until the yes: a missing store, an unclaimed one,
// and --dry-run leave home as it was.
func TestInitClaimReadsOnlyUntilYes(t *testing.T) {
	h := newInitHome(t, nil)
	before := snapshot(t, h.home)
	h.runInit(t, "n"+enter, "--claim")
	if code, out, errText := h.runInitCode(t, false, "", "--claim", "--dry-run"); code != 0 || !strings.Contains(out, "nothing changed") {
		t.Errorf("--claim --dry-run exited %d: %s%s", code, out, errText)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--claim on a missing store wrote %v", got)
	}
	if err := os.MkdirAll(filepath.Join(h.home, "recall-store"), 0o755); err != nil {
		t.Fatal(err)
	}
	before = snapshot(t, h.home)
	out := h.runInit(t, "n"+enter, "--claim")
	if strings.Contains(out, "stops doing both") || !strings.Contains(out, "No machine proposes for this store yet") {
		t.Errorf("unclaimed store:\n%s", out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--claim on an unclaimed store wrote %v", got)
	}
	h.runInit(t, "y"+enter, "--claim")
	if data, _ := os.ReadFile(filepath.Join(h.home, "recall-store", "learn", "reducer")); string(data) != "laptop-a\n" {
		t.Errorf("claim = %q", data)
	}
}

// --reconfigure lists a configured repo no session ran in, checked.
func TestInitReconfigureKeepsConfiguredRepos(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nrepos = [\"~/src/old\"]\n")
	out := h.runInit(t, enter+enter+enter+enter+"5"+enter+enter, "--reconfigure")
	if !strings.Contains(out, "[x] ~/src/old  configured") {
		t.Errorf("configured repo not listed:\n%s", out)
	}
	if s := setKeys(t, h.home); strings.Join(s.Learn.Repos, ",") != filepath.Join(h.home, "src", "old") {
		t.Errorf("learn.repos = %v", s.Learn.Repos)
	}
}

// With old jobs that run every step, init asks no timer question, and
// Next names the jobs, not a timer.
func TestInitNextWithOldJob(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[recur.jobs.loop]\nschedule = \"0 */6 * * *\"\ncommand = \"recall archive; recall observe --idle 6h; recall propose\"\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter)
	next := out[strings.Index(out, "\nNext:"):]
	if strings.Contains(out, "Run automatically?") || strings.Contains(next, "The timer runs") ||
		!strings.Contains(next, "Your recur jobs run every step of the loop") || strings.Contains(next, "Nothing proposes on a schedule") {
		t.Errorf("Next:\n%s", next)
	}
}

// A claim another host wins between init's read and write: init names
// it and doesn't propose.
func TestInitLosesClaimRace(t *testing.T) {
	raceStore = store.NewMem()
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[store]\nkind = \"racetest\"\n")
	out := h.runInit(t, enter+enter+enter+enter+enter+enter)
	if !strings.Contains(out, "laptop-b claimed this store first") || strings.Contains(out, "proposals: ") || h.runner.other != 0 {
		t.Errorf("lost race, %d other calls:\n%s", h.runner.other, out)
	}
}

// fakeInitLaunchctl tracks loaded labels in a temp directory.
func fakeInitLaunchctl(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "loaded"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
D="$(dirname "$0")/loaded"
label() { b="${1##*/}"; echo "${b%.plist}"; }
case "$1" in
print) [ -e "$D/$(label "$2")" ] || exit 113 ;;
bootout) L="$(label "$2")"; [ -e "$D/$L" ] || exit 3; rm -f "$D/$L" ;;
bootstrap) touch "$D/$(label "$3")" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "launchctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// On launchd the timer is a LaunchAgent under the temp home, named on the
// summary.
func TestInitInstallsLaunchAgent(t *testing.T) {
	h := newInitHome(t, vetSessions)
	fakeInitLaunchctl(t)
	initScheduler = "launchd"
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	plist := filepath.Join(h.home, "Library", "LaunchAgents", "recall.recur.recall-sync.plist")
	data, err := os.ReadFile(plist)
	if err != nil || !strings.Contains(string(data), "recall-sync") {
		t.Fatalf("plist: %v\n%s", err, out)
	}
	if !strings.Contains(out, "~/Library/LaunchAgents/recall.recur.recall-sync.plist: adds the timer") {
		t.Errorf("summary doesn't name the plist:\n%s", out)
	}
	if tab, _ := os.ReadFile(h.tab); len(tab) != 0 {
		t.Errorf("launchd init wrote the crontab: %s", tab)
	}
}

// --claim moves only the claim, so it refuses --advanced and --reconfigure.
func TestInitClaimRefusesOtherFlags(t *testing.T) {
	h := newInitHome(t, nil)
	before := snapshot(t, h.home)
	for _, flag := range []string{"--advanced", "--reconfigure"} {
		code, out, errText := h.runInitCode(t, true, "y"+enter, "--claim", flag)
		if code != 2 || !strings.Contains(errText, "init --claim asks only about the claim") || strings.Contains(out, "claim:") {
			t.Errorf("--claim %s exited %d:\n%s%s", flag, code, out, errText)
		}
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("a refused --claim wrote %v", got)
	}
}

// recordStore counts every call to the "recordtest" store, a shared
// store with no network, and every open of it.
type recordStore struct {
	*store.Mem
	calls *[]string
}

func (r recordStore) note(op, key string) { *r.calls = append(*r.calls, op+" "+key) }

func (r recordStore) Put(ctx context.Context, key string, rd io.Reader) error {
	r.note("put", key)
	return r.Mem.Put(ctx, key, rd)
}

func (r recordStore) PutIfAbsent(ctx context.Context, key string, rd io.Reader) error {
	r.note("putifabsent", key)
	return r.Mem.PutIfAbsent(ctx, key, rd)
}

func (r recordStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r.note("get", key)
	return r.Mem.Get(ctx, key)
}

func (r recordStore) Head(ctx context.Context, key string) (store.Info, error) {
	r.note("head", key)
	return r.Mem.Head(ctx, key)
}

func (r recordStore) List(ctx context.Context, prefix string) ([]string, error) {
	r.note("list", prefix)
	return r.Mem.List(ctx, prefix)
}

func (r recordStore) Delete(ctx context.Context, key string) error {
	r.note("delete", key)
	return r.Mem.Delete(ctx, key)
}

var (
	recordMem   = store.NewMem()
	recordCalls []string
)

func init() {
	store.Register("recordtest", func(context.Context, config.StoreSettings) (store.Store, error) {
		recordCalls = append(recordCalls, "open")
		return recordStore{recordMem, &recordCalls}, nil
	})
}

// On a store that isn't a local directory, init and --claim reach it only
// after the confirmation, and never under --dry-run; the summary says the
// claim and the cached observations are read then.
func TestInitReadsSharedStoreOnlyAfterConfirm(t *testing.T) {
	recordMem, recordCalls = store.NewMem(), nil
	if err := recordMem.Put(context.Background(), store.ReducerKey, strings.NewReader("laptop-b\n")); err != nil {
		t.Fatal(err)
	}
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[store]\nkind = \"recordtest\"\n")
	none := func(what string) {
		t.Helper()
		if len(recordCalls) != 0 {
			t.Errorf("%s reached the store: %v", what, recordCalls)
		}
		recordCalls = nil
	}

	out := h.dryRun(t)
	none("init --dry-run")
	for _, want := range []string{"init reads the claim from ~/recall-store/learn/reducer and ~/recall-store/learn/proposer once you confirm",
		"counted from this machine's copies of the observations; init reads the ones in ~/recall-store/ once you confirm",
		"unless another machine claimed it first"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary misses %q:\n%s", want, out)
		}
	}
	h.runInitCode(t, true, enter+enter+enter+enter, "--dry-run")
	none("init --dry-run in a terminal")
	// review, timer, 30 days, now, then no
	if out := h.runInit(t, enter+enter+enter+enter+"n"+enter); !strings.Contains(out, "init: nothing changed") {
		t.Errorf("a no:\n%s", out)
	}
	none("init answered no")
	h.runInitCode(t, false, "", "--claim", "--dry-run")
	none("init --claim --dry-run")
	out = h.runInit(t, "n"+enter, "--claim")
	none("init --claim answered no")
	if !strings.Contains(out, "init reads which machine proposes for ~/recall-store/ once you confirm") {
		t.Errorf("--claim doesn't say when it reads the claim:\n%s", out)
	}

	out = h.runInit(t, "y"+enter, "--claim")
	if len(recordCalls) == 0 || !strings.Contains(out, "claim: moved from laptop-b to laptop-a") {
		t.Errorf("a yes to --claim, store calls %v:\n%s", recordCalls, out)
	}
	recordCalls = nil
	out = h.runInit(t, enter+enter+"5"+enter+enter)
	if len(recordCalls) == 0 {
		t.Errorf("a yes to init, store calls %v:\n%s", recordCalls, out)
	}
}

// A schedule the shared config sets stays there on --reconfigure, and the
// summary and the next steps still name it.
func TestInitReconfigureKeepsSharedSchedule(t *testing.T) {
	h := newInitHome(t, vetSessions)
	dir := filepath.Join(h.home, ".config", "recall")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(shared), 0o644); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter, "--reconfigure")
	for _, want := range []string{
		"kept: the timer's schedule, `0 9 * * *`, as recur.jobs.recall-sync.schedule sets it; `recall sync` will archive, observe, and propose",
		"The timer runs `recall sync` on the cron schedule `0 9 * * *`; `recall status` shows its last run."} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "config.d", config.SetFile))
	if strings.Contains(string(data), "schedule") {
		t.Errorf("the drop-in copied the schedule:\n%s", data)
	}
}

// The next steps name the default schedule in words.
func TestInitNextNamesDefaultSchedule(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	if want := "The timer runs `recall sync` every Monday at noon; `recall status` shows its last run."; !strings.Contains(out, want) {
		t.Errorf("output misses %q:\n%s", want, out)
	}
}

// writeSharedConfig writes config.toml, the file a dotfiles repo shares.
func writeSharedConfig(t *testing.T, home, text string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "recall")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A timer a shared config declares is installed on a machine that lacks
// it, and left alone where it is current.
func TestInitInstallsSharedTimer(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter)
	for _, want := range []string{"your crontab: adds the line for the timer", "timer: recall-sync runs `recall sync` on \"0 9 * * *\"",
		"The timer runs `recall sync` on the cron schedule `0 9 * * *`"} {
		if !strings.Contains(out, want) {
			t.Errorf("first init misses %q:\n%s", want, out)
		}
	}
	tab, _ := os.ReadFile(h.tab)
	if !strings.Contains(string(tab), "recall-sync") {
		t.Fatalf("crontab = %q", tab)
	}
	out = h.runInit(t, enters(6))
	if strings.Contains(out, "your crontab:") || !strings.Contains(out, "timer: recall-sync is installed and current; nothing changed") {
		t.Errorf("second init:\n%s", out)
	}
	if again, _ := os.ReadFile(h.tab); string(again) != string(tab) {
		t.Errorf("second init changed the crontab:\n%s", again)
	}
}

// A timer a file turns off stays off on plain init, and the summary says
// how to turn it on.
func TestInitKeepsTimerOff(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\nenabled = false\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter)
	want := "kept: recur.jobs.recall-sync.command is already set, and the timer is off (recur.jobs.recall-sync.enabled = false); `recall init --reconfigure` turns it on"
	if !strings.Contains(out, want) || strings.Contains(out, "The timer runs") {
		t.Errorf("output misses %q:\n%s", want, out)
	}
	if tab, _ := os.ReadFile(h.tab); strings.Contains(string(tab), "recall-sync") {
		t.Errorf("crontab = %q", tab)
	}
}

// denyCrontabList makes the fake crontab -l fail as a permission error.
func denyCrontabList(t *testing.T, tab string) {
	t.Helper()
	script := "#!/bin/sh\nif [ \"$1\" = \"-l\" ]; then echo 'crontab: Permission denied' >&2; exit 1; fi\ncat > \"$(dirname \"$0\")/tab\"\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(tab), "crontab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A crontab init can't read is named on the summary and never written.
func TestInitUnreadableCrontab(t *testing.T) {
	h := newInitHome(t, vetSessions)
	mine := "MAILTO=x\n0 8 * * * echo mine\n"
	if err := os.WriteFile(h.tab, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	denyCrontabList(t, h.tab)
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	for _, want := range []string{"your crontab: couldn't read it (crontab -l: crontab: Permission denied), so init installs no timer",
		"The timer isn't installed: recall changes your crontab only once `crontab -l` succeeds, and it said \"crontab: Permission denied\". Fix that; only if `crontab -l` says you have none, `crontab /dev/null` creates an empty one. Then run `recall recur sync`."} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "adds the line") || strings.Contains(out, "The timer runs") {
		t.Errorf("summary promises a timer:\n%s", out)
	}
	if got, _ := os.ReadFile(h.tab); string(got) != mine {
		t.Errorf("crontab rewritten:\n%s", got)
	}
}

// A shared timer with no recur.env gets init's PATH; one a file sets stays.
func TestInitSharedTimerEnv(t *testing.T) {
	job := "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n"
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, job)
	h.runInit(t, enter+enter+"5"+enter+enter)
	if env := strings.Join(setKeys(t, h.home).Recur.Env, " "); !strings.HasPrefix(env, "PATH=/") || strings.Contains(env, os.TempDir()) {
		t.Errorf("recur.env = %q", env)
	}
	h = newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur]\nenv = [\"PATH=/opt/bin\"]\n\n"+job)
	h.runInit(t, enter+enter+"5"+enter+enter)
	if env := strings.Join(setKeys(t, h.home).Recur.Env, " "); env != "PATH=/opt/bin" {
		t.Errorf("recur.env = %q", env)
	}
}

// A crontab with recall's block out of place is listed before init moves it.
func TestInitListsCrontabRewrite(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n")
	h.runInit(t, enter+enter+"5"+enter+enter)
	tab, _ := os.ReadFile(h.tab)
	if err := os.WriteFile(h.tab, append(tab, "0 8 * * * echo mine\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enters(6))
	if !strings.Contains(out, "your crontab: moves recall's block back to the end") {
		t.Errorf("summary misses the rewrite:\n%s", out)
	}
	if got, _ := os.ReadFile(h.tab); !strings.HasSuffix(string(got), "# END recall-recur recall.recur\n") || !strings.Contains(string(got), "echo mine") {
		t.Errorf("crontab = %q", got)
	}
}

// A CRON_TZ change alone is listed before init rewrites the crontab.
func TestInitListsCronTZChange(t *testing.T) {
	h := newInitHome(t, vetSessions)
	job := "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n"
	writeSharedConfig(t, h.home, job)
	h.runInit(t, enter+enter+"5"+enter+enter)
	writeSharedConfig(t, h.home, "[recur]\ncron_tz = \"America/Chicago\"\n\n"+job)
	out := h.runInit(t, enters(6))
	if !strings.Contains(out, "your crontab: runs recall's lines in CRON_TZ=America/Chicago") || strings.Contains(out, "recall config doctor, which  when") {
		t.Errorf("summary misses the CRON_TZ change:\n%s", out)
	}
	if got, _ := os.ReadFile(h.tab); !strings.Contains(string(got), "CRON_TZ=America/Chicago") {
		t.Errorf("crontab = %q", got)
	}
}

// A setup error that isn't the crontab is named as itself.
func TestInitTimerSetupError(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur]\nenv = [\"bad\"]\n\n[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter)
	for _, want := range []string{"init installs no timer: recur.env wants NAME=value, got \"bad\"",
		"The timer isn't installed (recur.env wants NAME=value, got \"bad\"); fix that, then run `recall recur sync`."} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "couldn't read it") {
		t.Errorf("blames the crontab:\n%s", out)
	}
}

// With the crontab unreadable, a reconfigure that turns the timer off
// says the crontab keeps its lines.
func TestInitReconfigureUnreadableCrontab(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n")
	h.runInit(t, enter+enter+"5"+enter+enter)
	tab, _ := os.ReadFile(h.tab)
	denyCrontabList(t, h.tab)
	out := h.runInit(t, enter+enter+"2"+enter+"5"+enter+enter, "--reconfigure")
	if want := "your crontab keeps its current lines until `recall recur sync` can read it"; !strings.Contains(out, want) {
		t.Errorf("output misses %q:\n%s", want, out)
	}
	if got, _ := os.ReadFile(h.tab); string(got) != string(tab) {
		t.Errorf("crontab rewritten:\n%s", got)
	}
}

// A plan with recur keys and a current scheduler installs nothing.
func TestInitCurrentTimerRecurEnvOnly(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeSharedConfig(t, h.home, "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n")
	h.runInit(t, enter+enter+"5"+enter+enter)
	if err := os.Remove(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile)); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enters(6))
	if !strings.Contains(out, "recur.env") || !strings.Contains(out, "timer: recall-sync is installed and current; nothing changed") ||
		strings.Contains(out, "timer: recall-sync runs") {
		t.Errorf("output:\n%s", out)
	}
}

// fakeCLIUnder puts an executable claude in dir and dir on PATH first.
func fakeCLIUnder(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// testOnlyPATH keeps the PATH entries under the test's temp root and adds
// links to the tools init's fakes use, so no real CLI is on PATH.
func testOnlyPATH(t *testing.T, root string) {
	t.Helper()
	tools := filepath.Join(root, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sh", "cat", "dirname", "touch", "rm", "mkdir", "git"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{tools}
	for _, e := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.HasPrefix(e, filepath.Dir(root)+string(filepath.Separator)) {
			keep = append(keep, e)
		}
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
}

// A runner CLI only under TMPDIR, which recur.env's PATH drops, is named
// on the summary; one in a kept directory isn't.
func TestInitWarnsCLIOffTimerPath(t *testing.T) {
	root := t.TempDir()
	tmp := filepath.Join(root, "tmp")
	t.Setenv("TMPDIR", tmp)
	h := newInitHome(t, vetSessions)
	fnm := filepath.Join(tmp, "fnm_multishells", "1", "bin")
	testOnlyPATH(t, root)
	fakeCLIUnder(t, fnm)
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	if want := "warning: the timer's PATH in recur.env leaves out " + fnm + ", where claude is"; !strings.Contains(out, want) {
		t.Errorf("output misses %q:\n%s", want, out)
	}

	h = newInitHome(t, vetSessions)
	fakeCLIUnder(t, filepath.Join(root, "keep", "bin"))
	if out := h.runInit(t, enter+enter+enter+"5"+enter+enter); strings.Contains(out, "timer's PATH") {
		t.Errorf("warned about a kept directory:\n%s", out)
	}
}

// On a shared store, jobs that run archive, observe, and propose still
// leave the upload to `recall sync`, so init offers the timer, and a yes
// turns those jobs off.
func TestInitSharedStoreStepJobsAskForTimer(t *testing.T) {
	sharedStore = store.NewMem()
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[store]\nkind = \"sharedtest\"\n"+
		"[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive-chats run\"\n"+
		"[recur.jobs.learn]\nschedule = \"0 10 * * 1\"\ncommand = \"recall learn map && recall learn run\"\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter)
	for _, want := range []string{"Run automatically?", "turns off archive-chats, learn, which it replaces"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	s := setKeys(t, h.home)
	if _, ok := s.Recur.Jobs[config.SyncJob]; !ok {
		t.Errorf("no %s job: %v", config.SyncJob, s.Recur.Jobs)
	}
	for _, name := range []string{"archive-chats", "learn"} {
		if _, on := s.Recur.Jobs[name]; on {
			t.Errorf("%s is still on", name)
		}
	}
}

// With more than one agent enabled, plain init asks which runs recall's
// prompts, in table order, and the loop's defaults follow the answer.
func TestInitAsksRunner(t *testing.T) {
	for _, tc := range []struct {
		agents         []string
		options, call  string
		runner, skills string
		trailer        string
	}{
		{[]string{"kiro"}, "  1. claude\n  2. kiro\nAnswer [1]: ",
			"call kiro-cli, and claude sessions are only archived and observed",
			"kiro", ".kiro", "Co-Authored-By: Kiro"},
		{[]string{"codex", "kiro"}, "  1. claude\n  2. codex\n  3. kiro\nAnswer [1]: ",
			"call codex, and claude and kiro sessions are only archived and observed",
			"codex", ".codex", "Co-Authored-By: Codex"},
	} {
		h := newInitHome(t, vetSessions)
		for _, name := range tc.agents {
			if err := os.MkdirAll(filepath.Join(h.home, "."+name, "sessions"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// A fake codex beside the fake gh, so init never finds a real one.
		if err := os.WriteFile(filepath.Join(filepath.Dir(h.tab), "codex"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		out := h.runInit(t, enters(3)+"2"+enter+noNow+enter)
		for _, want := range []string{runnerQuestion + "\n", tc.options, tc.call} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: output misses %q:\n%s", tc.agents, want, out)
			}
		}
		l := setKeys(t, h.home).Learn
		if l.Runner != tc.runner || l.Skills != filepath.Join(h.home, tc.skills, "skills") ||
			l.EvidenceTrailer != tc.trailer || l.ObserveModel != "auto" {
			t.Errorf("%v: runner, skills, trailer, observe model = %q, %q, %q, %q", tc.agents, l.Runner, l.Skills, l.EvidenceTrailer, l.ObserveModel)
		}
	}
}

// --reconfigure with one agent enabled writes it in place of a runner a
// file names that isn't enabled here.
func TestInitReconfigureWritesOnlyAgent(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nrunner = \"kiro\"\n")
	out := h.runInit(t, enters(3)+noNow+enter, "--reconfigure")
	if strings.Contains(out, runnerQuestion) || !strings.Contains(out, `runner: claude, as init sets it, in place of "kiro" set before; `) {
		t.Errorf("output:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", "90-set.local.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "runner = 'claude'") {
		t.Errorf("drop-in doesn't set the runner:\n%s", data)
	}
}

// --reconfigure asks again, defaulting to the configured runner, and
// writes the answer to the drop-in.
func TestInitReconfigureAsksRunner(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, h.home, "[harness.kiro]\n\n[learn]\nrunner = \"kiro\"\n")
	out := h.runInit(t, enters(3)+enter+noNow+enter, "--reconfigure")
	if !strings.Contains(out, runnerQuestion+"\n") || !strings.Contains(out, "  2. kiro\nAnswer [2]: ") {
		t.Errorf("no runner question defaulting to kiro:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", "90-set.local.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "runner = 'kiro'") {
		t.Errorf("drop-in doesn't set the runner:\n%s", data)
	}
}

// askRunner offers only agents whose CLI is on PATH, replaces a configured
// runner whose CLI is missing when another enabled agent's isn't, and
// writes nothing when no enabled agent's CLI is on PATH.
func TestAskRunnerPath(t *testing.T) {
	both := "[harness.kiro]\n"
	claudeOnly := "[harness.kiro]\nenabled = false\n"
	for _, tc := range []struct {
		name, toml  string
		bins        []string
		a           config.Answers
		ask, runner string
	}{
		{"unset, only kiro-cli", both, []string{"kiro-cli"}, config.Answers{},
			"1. claude (unavailable: claude isn't on PATH)\n  2. kiro\nAnswer [2]: ", "kiro"},
		{"unset, no CLI", both, nil, config.Answers{}, "", ""},
		{"configured CLI missing", both + "[learn]\nrunner = \"claude\"\n", []string{"kiro-cli"}, config.Answers{},
			"Answer [2]: ", "kiro"},
		{"configured CLI present", both + "[learn]\nrunner = \"claude\"\n", []string{"claude", "kiro-cli"}, config.Answers{}, "", ""},
		{"configured, no CLI", both + "[learn]\nrunner = \"claude\"\n", nil, config.Answers{}, "", ""},
		{"turned off, one left", both + "[learn]\nrunner = \"claude\"\n", []string{"kiro-cli"},
			config.Answers{Detected: []string{"claude", "kiro"}, Off: []string{"claude"}}, "", "kiro"},
		{"turned off, one left without its CLI", both + "[learn]\nrunner = \"claude\"\n", []string{"claude"},
			config.Answers{Detected: []string{"claude", "kiro"}, Off: []string{"claude"}}, "", ""},
		{"not enabled here, CLI missing", claudeOnly + "[learn]\nrunner = \"kiro\"\n", []string{"claude"}, config.Answers{}, "", "claude"},
		{"not enabled here, CLI present", claudeOnly + "[learn]\nrunner = \"kiro\"\n", []string{"claude", "kiro-cli"}, config.Answers{}, "", ""},
		{"not enabled here, reconfigure", claudeOnly + "[learn]\nrunner = \"kiro\"\n", []string{"claude", "kiro-cli"},
			config.Answers{Reconfigure: true}, "", "claude"},
		{"one enabled, its CLI missing", claudeOnly + "[learn]\nrunner = \"kiro\"\n", []string{"kiro-cli"},
			config.Answers{Reconfigure: true}, "", ""},
	} {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".claude", "projects"), 0o755); err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(home, "config.toml")
		if err := os.WriteFile(base, []byte(tc.toml), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(base)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings(home, "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		for _, b := range tc.bins {
			if err := os.WriteFile(filepath.Join(bin, b), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", bin)
		var out strings.Builder
		raw := &prompt.FakeRaw{}
		a := tc.a
		if err := askRunner(prompt.New(strings.NewReader(enter), &out, raw.Raw), c, &archiveEnv{home: home, settings: s}, &a); err != nil {
			t.Fatal(err)
		}
		got := strings.ReplaceAll(out.String(), "\r\n", "\n")
		if tc.ask == "" && got != "" || tc.ask != "" && !strings.Contains(got, tc.ask) || a.Runner != tc.runner {
			t.Errorf("%s: runner %q, want %q; asked:\n%s", tc.name, a.Runner, tc.runner, got)
		}
	}
}

// The cost of observing counts the sessions of every agent init turns on,
// whichever agent runs the prompts.
func TestInitWindowCountsEveryEnabledAgent(t *testing.T) {
	v2, err := os.ReadFile(filepath.Join("..", "..", "internal", "harness", "kiro", "testdata", "v2.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	every := map[string]string{}
	for _, pick := range []string{"1", "2"} {
		h := newInitHome(t, vetSessions)
		src := filepath.Join(h.home, ".kiro", "sessions", "cli", "abc.jsonl")
		if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, v2, 0o644); err != nil {
			t.Fatal(err)
		}
		out := h.runInit(t, enters(3)+pick+enter+noNow+enter)
		for _, line := range strings.Split(out, "\n") {
			if l, ok := strings.CutPrefix(strings.TrimSpace(line), "4. every session on disk: "); ok {
				every[pick], _, _ = strings.Cut(l, " observe call(s)")
			}
		}
	}
	if every["1"] == "" || every["1"] != every["2"] {
		t.Errorf("observe calls for every session: claude runner %q, kiro runner %q", every["1"], every["2"])
	}
}

// Enter to every question on a new machine gives DefaultAnswers.
func TestInitEnterGivesDefaultAnswers(t *testing.T) {
	h := newInitHome(t, nil)
	h.setGH(t, true)
	c, err := config.Load(config.DefaultBase(h.home))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings(h.home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	env := &archiveEnv{home: h.home, settings: s}
	ask := prompt.New(strings.NewReader(strings.Repeat(enter, 4)), io.Discard, h.raw.Raw)
	f := initFacts{survey: sessionSurvey{repos: []repoCount{{root: filepath.Join(h.home, "src", "alpha"), sessions: 1}}}}
	ch, err := askInit(context.Background(), ask, c, env, f)
	if err != nil {
		t.Fatal(err)
	}
	got, want := ch.answers, config.DefaultAnswers()
	if got.Store != want.Store || got.Proposes != want.Proposes || got.Review != want.Review ||
		got.Schedule != want.Schedule || got.Repos == nil || len(got.Repos) != len(want.Repos) {
		t.Errorf("answers = %+v, want %+v", got, want)
	}
}
