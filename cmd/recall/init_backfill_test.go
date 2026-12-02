package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/store"
)

// initRunner stands in for the harness CLI during init: the map observes
// the go vet correction with the owner's words and judges the rules it is
// shown (the force push rule broken where the owner pushed, the commit
// subject rule never relevant, the rest followed), and the reduce proposes a rule citing the first
// candidate it reads.
type initRunner struct {
	mu    sync.Mutex
	maps  int
	other int
	// pings counts init's model checks, which fail with pingErr.
	pings   []model.Call
	pingErr error
}

func (r *initRunner) Run(ctx context.Context, call model.Call, input string) (string, model.Usage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if input == model.PingPrompt {
		r.pings = append(r.pings, call)
		if r.pingErr != nil {
			return "", model.Usage{}, r.pingErr
		}
		return "ok\n", model.Usage{}, nil
	}
	if strings.Contains(input, "# CANDIDATES") {
		r.other++
		i := strings.Index(input, "Candidate[")
		if i < 0 {
			return "## Proposals\n\n(none)\n", model.Usage{}, nil
		}
		id := input[i+len("Candidate["):]
		id = id[:strings.Index(id, "]")]
		return fmt.Sprintf(`## Proposals

### add: Run go vet before done
- target: ~/.claude/CLAUDE.md
- rule: Run go vet before saying a change is done.
- evidence: %s
- why: the owner asked for it in several sessions
`, id), model.Usage{}, nil
	}
	if !strings.Contains(input, "# SESSION") {
		r.other++
		return "NONE\n", model.Usage{}, nil
	}
	r.maps++
	var out []string
	if !strings.Contains(input, "unrelated") {
		out = append(out, `Quote: "run go vet before you say it's done"`,
			"Observation[correction]: Run go vet before saying a change is done.")
	}
	if _, rules, ok := strings.Cut(input, "# CURRENT RULES"); ok {
		for _, line := range strings.Split(rules, "\n") {
			id, text, ok := strings.Cut(strings.TrimPrefix(line, "Rule["), "]")
			if !ok || !strings.HasPrefix(line, "Rule[") {
				continue
			}
			switch {
			case strings.Contains(text, "commit subjects"):
				// never comes up
			case strings.Contains(text, "force push") && strings.Contains(input, "then push"):
				out = append(out, "Rule["+id+"]: violated - pushed without asking")
			case strings.Contains(text, "force push"):
			default:
				out = append(out, "Rule["+id+"]: followed")
			}
		}
	}
	if len(out) == 0 {
		return "NONE\n", model.Usage{}, nil
	}
	return strings.Join(out, "\n") + "\n", model.Usage{}, nil
}

// initHome is a fresh machine: a temp home with a ~/.claude checkout whose
// CLAUDE.md holds rules, and claude sessions from the last few days. Its
// crontab and gh are fakes on PATH, and its terminal a fake raw mode.
type initHome struct {
	home   string
	runner *initRunner
	raw    *prompt.FakeRaw
	// tab is the fake crontab's file; gh and kiro are the fake gh's and
	// kiro-cli's scripts, and tmp the test's temp root.
	tab, gh, kiro, tmp string
}

func newInitHome(t *testing.T, sessions map[string]string) *initHome {
	t.Helper()
	isolateGit(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("RECALL_CONFIG", "")
	t.Setenv("RECALL_HOOK", "")
	dot := filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(dot, "projects", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := "# Rules\n\n- Ask before any force push.\n- Keep commit subjects under 72 characters.\n- Run the tests before committing.\n"
	if err := os.WriteFile(filepath.Join(dot, "CLAUDE.md"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dot, ".gitignore"), []byte("projects/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dot, "init", "-q")
	gitIn(t, dot, "add", "-A")
	gitIn(t, dot, "commit", "-q", "-m", "seed")
	day := 0
	for id, prompt := range sessions {
		day++
		writeInitSession(t, home, id, prompt, filepath.Join(home, "w"), time.Duration(day)*24*time.Hour)
	}
	h := &initHome{home: home, runner: &initRunner{}, raw: &prompt.FakeRaw{}}
	h.tab = fakeStatusCrontab(t)
	h.gh = filepath.Join(filepath.Dir(h.tab), "gh")
	h.setGH(t, false)
	// A fake kiro-cli beside the fake gh, so no init test runs a real one.
	h.kiro = filepath.Join(filepath.Dir(h.tab), "kiro-cli")
	if err := os.WriteFile(h.kiro, []byte("#!/bin/sh\nREC="+filepath.Dir(h.tab)+"\n"+recordingKiroCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	h.tmp = filepath.Dir(filepath.Dir(h.tab))
	editor := &model.FakeEditor{Apply: func(input string, dirs []string) (string, error) {
		var out []string
		for _, line := range strings.Split(input, "\n") {
			if p, ok := strings.CutPrefix(line, "- edit: "); ok {
				data, err := os.ReadFile(p)
				if err != nil {
					return "", err
				}
				data = append(data, "- Run go vet before saying a change is done.\n"...)
				if err := os.WriteFile(p, data, 0o644); err != nil {
					return "", err
				}
				out = append(out, "Applied[add]: Run go vet before done -- "+p)
			}
		}
		return strings.Join(out, "\n"), nil
	}}
	isolateAWS(t)
	oldEnv, oldIn, oldTerm, oldRaw, oldSched, oldGH, oldKiro, oldGOOS := initEnv, initStdin, initTerminal, initRaw, initScheduler, initGH, kiroPowerCLI, initGOOS
	oldCfg, oldAdmin, oldOpen := initAWSConfig, initS3Admin, storeOpen
	t.Cleanup(func() {
		initEnv, initStdin, initTerminal, initRaw, initScheduler, initGH, kiroPowerCLI, initGOOS = oldEnv, oldIn, oldTerm, oldRaw, oldSched, oldGH, oldKiro, oldGOOS
		initAWSConfig, initS3Admin, storeOpen = oldCfg, oldAdmin, oldOpen
	})
	initAWSConfig = func(context.Context, string) (aws.Config, error) { return aws.Config{}, errors.New("no AWS in tests") }
	storeOpen = func(ctx context.Context, s config.StoreSettings) (store.Store, error) {
		if s.Kind == "s3" {
			return nil, errors.New("no AWS in tests")
		}
		return store.Open(ctx, s)
	}
	initTerminal = func() bool { return false }
	initRaw, initScheduler, initGH, kiroPowerCLI, initGOOS = h.raw.Raw, "cron", "gh", "kiro-cli", "linux"
	initEnv = func() (*archiveEnv, error) {
		env, err := loadArchiveEnv()
		if err != nil {
			return nil, err
		}
		env.settings.Host = "laptop-a"
		for i := range env.harnesses {
			env.harnesses[i] = stubInventoryHarness{env.harnesses[i]}
		}
		env.runner, env.editor = h.runner, editor
		return env, nil
	}
	return h
}

// isolateAWS clears AWS_* and points the shared config files at an empty
// temp dir, so nothing reads ~/.aws.
func isolateAWS(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "AWS_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

// setGH makes the fake gh's auth status pass or fail.
func (h *initHome) setGH(t *testing.T, signedIn bool) {
	t.Helper()
	code := "1"
	if signedIn {
		code = "0"
	}
	if err := os.WriteFile(h.gh, []byte("#!/bin/sh\nexit "+code+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// writeInitSession writes a claude session that ran in cwd, ago in the past.
func writeInitSession(t *testing.T, home, id, prompt, cwd string, ago time.Duration) {
	t.Helper()
	when := time.Now().Add(-ago)
	ts := when.UTC().Format(time.RFC3339)
	lines := fmt.Sprintf(`{"type":"user","timestamp":%q,"cwd":%q,"entrypoint":"cli","message":{"role":"user","content":%q}}
{"type":"assistant","timestamp":%q,"message":{"model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}}
`, ts, cwd, prompt, ts)
	path := filepath.Join(home, ".claude", "projects", "p", id+".jsonl")
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// Keys for init's questions: Enter takes a default.
const (
	enter = "\r"
	// freshDefaults answers every question on a fresh machine with no
	// repos: proposes, branch, timer, 30 days, now, and confirms.
	freshDefaults = enter + enter + enter + enter + enter + enter
)

// runInit runs recall init on a terminal with keys typed, and returns
// what it printed; it fails the test on a nonzero exit.
func (h *initHome) runInit(t *testing.T, keys string, args ...string) string {
	t.Helper()
	code, out, errText := h.runInitCode(t, true, keys, args...)
	if code != 0 {
		t.Fatalf("recall init exited %d:\n%s%s", code, out, errText)
	}
	return out
}

// dryRun runs recall init --dry-run with no terminal.
func (h *initHome) dryRun(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errText := h.runInitCode(t, false, "", append([]string{"--dry-run"}, args...)...)
	if code != 0 {
		t.Fatalf("recall init --dry-run exited %d:\n%s%s", code, out, errText)
	}
	return out
}

func (h *initHome) runInitCode(t *testing.T, terminal bool, keys string, args ...string) (code int, out, errText string) {
	t.Helper()
	h.checkKiroCLI(t)
	initStdin = strings.NewReader(keys)
	initTerminal = func() bool { return terminal }
	dir := t.TempDir()
	o, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := os.Create(filepath.Join(dir, "err"))
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = o, e
	code = run(append([]string{"init"}, args...))
	os.Stdout, os.Stderr = stdout, stderr
	o.Close()
	e.Close()
	data, _ := os.ReadFile(o.Name())
	errData, _ := os.ReadFile(e.Name())
	if in, restored := h.raw.Counts(); in != restored {
		t.Errorf("raw mode entered %d times, restored %d", in, restored)
	}
	return code, strings.ReplaceAll(string(data), "\r\n", "\n"), string(errData)
}

// checkKiroCLI fails the test when init's kiro-cli would resolve outside
// the test's temp dirs.
func (h *initHome) checkKiroCLI(t *testing.T) {
	t.Helper()
	p, err := exec.LookPath(kiroPowerCLI)
	if err != nil {
		return
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(h.tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(real, root+string(filepath.Separator)) {
		t.Fatalf("init would run %s, outside the test's temp dir %s", real, root)
	}
}

// vetSessions has five sessions with the same correction and one without,
// so halfway through any map order at least two of them are observed.
var vetSessions = map[string]string{
	"sess-a": "run go vet before you say it's done",
	"sess-b": "again: run go vet before you say it's done",
	"sess-c": "please run go vet before you say it's done, every time",
	"sess-e": "you forgot again; run go vet before you say it's done",
	"sess-f": "run go vet before you say it's done, then push",
	"sess-d": "an unrelated question about the weather",
}

// A fresh init, every answer its default, observes the last 30 days,
// reports, and on the proposing machine proposes, with no other command.
func TestInitBackfillMapsAndReduces(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, freshDefaults)
	t.Log(out)
	for _, want := range []string{
		"See results now?",
		"  2. the last 30 days: 6 observe call(s), about $0.13",
		"Send proposals now, or at the next sync?",
		"Good to go? [Y/n] ",
		"backfill: observing 6 session(s) from the last 30 days",
		"/6] observed claude/",
		"observe: 6 observed",
		"proposals: ",
		"apply: 1 change(s) for review",
		"backfill: done in",
		"backfill: halfway there.",
		"What recall noticed in 6 session(s) since ",
		"  correction, in 5 sessions, ",
		"    Run go vet before saying a change is done.",
		`    you said: "run go vet before you say it's done"`,
		"apply add: Run go vet before done",
		"`recall report` shows this again any time.",
		"Your rules, by what the same sessions show (3):",
		"  broken (1):\n    r-0001 ~/.claude/CLAUDE.md: Ask before any force push.\n      broken in 1, followed in 0, of 1 relevant session(s)\n",
		"  followed (1):\n    r-0003 ~/.claude/CLAUDE.md: Run the tests before committing.\n      followed in 6 of 6 relevant session(s)\n",
		"  never relevant (1):\n    r-0002 ~/.claude/CLAUDE.md: Keep commit subjects under 72 characters.\n      relevant in none of 6 judged session(s)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("init output misses %q:\n%s", want, out)
		}
	}
	// The report comes before the proposals.
	if r, p := strings.Index(out, "`recall report` shows this again"), strings.Index(out, "proposals: "); r < 0 || p < r {
		t.Errorf("report at %d, proposals at %d; want the report first", r, p)
	}
	if strings.Contains(out, "recall observe --since 30d --dry-run") {
		t.Errorf("init still printed the observe commands after the backfill:\n%s", out)
	}
	if h.runner.maps != 6 {
		t.Errorf("map calls = %d, want 6", h.runner.maps)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".local", "state", "recall", "hook-learn.stamp")); err != nil {
		t.Errorf("learn stamp: %v", err)
	}

	// Again: the set keys' questions are skipped, and nothing is left to observe.
	again := h.runInit(t, enter+enter+enter)
	for _, skipped := range []string{"Will this machine", "How do you want", "Run automatically?"} {
		if strings.Contains(again, skipped) {
			t.Errorf("second init asked %q:\n%s", skipped, again)
		}
	}
	if !strings.Contains(again, "backfill: no session from the last 30 days needs observing") {
		t.Errorf("second init:\n%s", again)
	}
}

// No to question 5 observes nothing and prints the commands for later.
func TestInitBackfillDeclined(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, enter+enter+enter+"5"+enter+enter)
	if strings.Contains(out, "Send proposals now") {
		t.Errorf("asked the follow-up after a no:\n%s", out)
	}
	if h.runner.maps+h.runner.other != 0 {
		t.Errorf("a declined backfill called the model %d time(s)", h.runner.maps+h.runner.other)
	}
	if !strings.Contains(out, "recall observe --since 30d && recall propose") {
		t.Errorf("declined init dropped the observe commands:\n%s", out)
	}
}

// The window question 5 picks is the one observed.
func TestInitBackfillWindow(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeInitSession(t, h.home, "sess-old", "run go vet before you say it's done", filepath.Join(h.home, "w"), 20*24*time.Hour)
	out := h.runInit(t, enter+enter+enter+"1"+enter+"2"+enter+enter)
	if !strings.Contains(out, "backfill: observing 6 session(s) from the last 7 days") || h.runner.maps != 6 {
		t.Errorf("7 days observed %d:\n%s", h.runner.maps, out)
	}
	h = newInitHome(t, vetSessions)
	writeInitSession(t, h.home, "sess-old", "run go vet before you say it's done", filepath.Join(h.home, "w"), 20*24*time.Hour)
	h.runInit(t, enter+enter+enter+"4"+enter+"2"+enter+enter)
	if h.runner.maps != 7 {
		t.Errorf("every session observed %d, want 7", h.runner.maps)
	}
}

// "At the next sync" stops after the report and writes no stamp, so the
// first sync proposes; after "now", a sync an hour later doesn't.
func TestInitProposalsNowOrNextSync(t *testing.T) {
	stamp := func(h *initHome) bool {
		_, err := os.Stat(filepath.Join(h.home, ".local", "state", "recall", "hook-learn.stamp"))
		return err == nil
	}
	sync := func(t *testing.T, h *initHome) string {
		env, err := initEnv()
		if err != nil {
			t.Fatal(err)
		}
		env.clk = &clock.Fake{T: time.Now().Add(time.Hour)}
		var res string
		out := captureStdout(t, func() { res, _ = proposeStep(context.Background(), env, h.runner, false) })
		return res + ": " + out
	}

	h := newInitHome(t, vetSessions)
	out := h.runInit(t, enter+enter+enter+enter+"2"+enter+enter)
	if h.runner.maps != 6 || h.runner.other != 0 || strings.Contains(out, "proposals: ") || stamp(h) {
		t.Errorf("next sync: %d maps, %d other, stamp %v:\n%s", h.runner.maps, h.runner.other, stamp(h), out)
	}
	if got := sync(t, h); !strings.HasPrefix(got, resultOK) || h.runner.other == 0 {
		t.Errorf("the sync after a next-sync init: %s", got)
	}

	h = newInitHome(t, vetSessions)
	h.runInit(t, freshDefaults)
	if !stamp(h) {
		t.Fatal("no stamp after proposing now")
	}
	other := h.runner.other
	if got := sync(t, h); !strings.HasPrefix(got, resultNotDue) || h.runner.other != other {
		t.Errorf("the sync an hour after a now init: %s", got)
	}
}

// A machine whose store another host proposes for observes its own
// sessions, is never asked the follow-up, and never proposes.
func TestInitBackfillMapsOnlyOffTheReducer(t *testing.T) {
	h := newInitHome(t, vetSessions)
	claimStore(t, h.home, "laptop-b")
	out := h.runInit(t, enter+enter+enter+enter)
	for _, bad := range []string{"How do you want", "Send proposals now", "proposals: "} {
		if strings.Contains(out, bad) {
			t.Errorf("a machine under laptop-b's claim printed %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "laptop-b is this store's proposing machine") {
		t.Errorf("no claim line:\n%s", out)
	}
	if h.runner.maps != 6 || h.runner.other != 0 {
		t.Errorf("map calls %d, other calls %d; want 6 and 0", h.runner.maps, h.runner.other)
	}
}

func TestMapEstimate(t *testing.T) {
	s := kiroSettings(true)
	s.Learn.Runner, s.Learn.ObserveModel, s.Learn.ObserveWorkers = "kiro", "auto", 4
	if got, want := mapEstimate(s, 100, 1_000_000, 0), "100 observe call(s), about 10.0 credits (0.1 credits each on auto, prices as of 2026-11-27) and 4 minute(s) at 4 at a time"; got != want {
		t.Errorf("kiro estimate = %q, want %q", got, want)
	}
	// 2M chars is 500k input tokens; each of 10 calls adds 4k chars of
	// context (1k tokens) and the CLI's prompt; all at $2, plus 10 calls'
	// output allowance at $10.
	s.Learn.Runner, s.Learn.ObserveModel = "claude", "sonnet"
	in := 500_000 + 10*(1000+config.CLIPromptTokens("claude"))
	cost := float64(in)*2/1e6 + 10*config.ObserveOutputTokens*10/1e6
	want := fmt.Sprintf("10 observe call(s), about $%.2f (about %s input tokens on sonnet at $2 in and $10 out per million, prices as of 2026-11-27) and 1 minute(s) at 4 at a time", cost, roundTokens(in))
	if got := mapEstimate(s, 10, 2_000_000, 4000); got != want {
		t.Errorf("claude estimate = %q, want %q", got, want)
	}
	s.Learn.ObserveModel = "sonnet-9"
	want = fmt.Sprintf("1 observe call(s), about %s input tokens on sonnet-9 (price unknown for model sonnet-9) and 1 minute(s) at 4 at a time",
		roundTokens(25+config.CLIPromptTokens("claude")))
	if got := mapEstimate(s, 1, 100, 0); got != want {
		t.Errorf("unpriced model estimate = %q, want %q", got, want)
	}
	s.Learn.Runner = "unknown"
	if got, want := mapEstimate(s, 1, 100, 0), "1 observe call(s), about 25 input tokens on sonnet-9 (price unknown for model sonnet-9) and 1 minute(s) at 4 at a time"; got != want {
		t.Errorf("unknown runner estimate = %q, want %q", got, want)
	}
	// Codex doesn't report a price, so its estimate is tokens only.
	s.Learn.Runner, s.Learn.ObserveModel = "codex", "auto"
	in = 500_000 + 10*(1000+config.CLIPromptTokens("codex"))
	want = fmt.Sprintf("10 observe call(s), about %s input tokens on auto (codex doesn't report a price) and 1 minute(s) at 4 at a time", roundTokens(in))
	if got := mapEstimate(s, 10, 2_000_000, 4000); got != want {
		t.Errorf("codex estimate = %q, want %q", got, want)
	}
}

// Init's plan names the runner the loop will call, set or not.
func TestInitNamesRunner(t *testing.T) {
	h := newInitHome(t, nil)
	out := h.dryRun(t)
	if !strings.Contains(out, "runner: claude, learn.runner's default for the enabled harnesses; observe, propose, and apply call claude\n") {
		t.Errorf("no default runner line:\n%s", out)
	}
	if strings.Contains(out, "set learn.runner") || strings.Contains(out, runnerQuestion) {
		t.Errorf("init plans or asks for learn.runner:\n%s", out)
	}
	dir := filepath.Join(h.home, ".config", "recall")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[harness.kiro]\n[learn]\nrunner = \"kiro\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out = h.dryRun(t)
	if !strings.Contains(out, "runner: kiro, as configured; observe, propose, and apply call kiro-cli, and claude sessions are only archived and observed\n") {
		t.Errorf("no configured runner line:\n%s", out)
	}
	if strings.Contains(out, runnerQuestion) {
		t.Errorf("init asks for a configured runner:\n%s", out)
	}
	// Synced from another machine, naming an agent that isn't enabled here.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[learn]\nrunner = \"kiro\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := h.dryRun(t); !strings.Contains(out, "runner: kiro, as configured, though kiro isn't enabled here; observe, propose, and apply call kiro-cli, and claude sessions are only archived and observed\n") {
		t.Errorf("no runner line for an agent not enabled here:\n%s", out)
	}
}

// The context the runner's CLI loads into every call counts in characters.
func TestLoadedContextChars(t *testing.T) {
	home := t.TempDir()
	if n := loadedContextChars("claude", home); n != 0 {
		t.Errorf("no context file = %d chars", n)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("- Vérifie ça.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := loadedContextChars("claude", home); n != 14 {
		t.Errorf("context = %d chars, want 14", n)
	}
	if n := loadedContextChars("unknown", home); n != 0 {
		t.Errorf("an unknown runner's context = %d chars", n)
	}
}
