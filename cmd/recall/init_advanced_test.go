package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// setGHLogin makes the fake gh signed in, with gh api user printing login,
// or failing when login is "".
func (h *initHome) setGHLogin(t *testing.T, login string) {
	t.Helper()
	api := "echo 'HTTP 401: Bad credentials' >&2; exit 1"
	if login != "" {
		api = "echo " + login
	}
	api = "touch \"$(dirname \"$0\")/gh-api-called\"; " + api
	script := "#!/bin/sh\ncase \"$1\" in\napi) " + api + " ;;\nesac\nexit 0\n"
	if err := os.WriteFile(h.gh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// setGitHubApp puts a fake credential command on PATH, or names one that
// isn't there.
func setGitHubApp(t *testing.T, installed bool) {
	t.Helper()
	old := initGitHubApp
	t.Cleanup(func() { initGitHubApp = old })
	initGitHubApp = "recall-github-app-fake"
	if !installed {
		return
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, initGitHubApp), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Keys for a fresh machine's plain questions before the advanced ones:
// proposes, a pull request, and the timer; noNow answers the window
// question after them.
const (
	plainPR = enter + "2" + enter + enter
	noNow   = "5" + enter
)

// enters is n presses of Enter.
func enters(n int) string { return strings.Repeat(enter, n) }

// With the App on PATH and gh signed in, Enter writes the bot's command
// and assigns the owner, and changes nothing else.
func TestInitAdvancedDefaults(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGHLogin(t, "you")
	setGitHubApp(t, true)
	// agents, bot, assignee, redaction, three models and efforts, check, timer, go
	out := h.runInit(t, plainPR+enters(12)+noNow+enter, "--advanced")
	for _, want := range []string{"Which agents should recall archive and observe?", "[x] claude",
		"Open pull requests as a bot?", "Assign pull requests to?", "Answer [you]: ", "Turn redaction off?",
		"Model for observe?", "Answer [sonnet]: ", "Effort for observe?", "low, medium, high, xhigh, max",
		"Command to run on each staged diff before commit?",
		"open pull requests as the bot recall-github-app-fake supplies a credential for", "assign each pull request to you"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	s := setKeys(t, h.home)
	if got := strings.Join(s.Review.Credentials.Command, " "); got != "recall-github-app-fake token" {
		t.Errorf("credentials command = %q", got)
	}
	if strings.Join(s.Review.Assignees, ",") != "you" || !s.Archive.Redact || s.Learn.ObserveModel != "sonnet" || s.Learn.ObserveEffort != "" || s.Learn.Check != "" {
		t.Errorf("assignees %v, redact %v, map %q %q, check %q", s.Review.Assignees, s.Archive.Redact, s.Learn.ObserveModel, s.Learn.ObserveEffort, s.Learn.Check)
	}
	if _, on := s.Harnesses[config.HarnessClaude]; !on {
		t.Error("claude turned off")
	}
}

// With the App missing, the bot defaults to no, says how to get it, and
// can't be picked; a failing gh leaves the assignee empty and says why.
func TestInitAdvancedNoAppNoLogin(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGHLogin(t, "")
	setGitHubApp(t, false)
	out := h.runInit(t, plainPR+enter+"1"+enter+enters(11)+noNow+enter, "--advanced")
	for _, want := range []string{"recall-github-app-fake isn't on PATH; `brew install --cask recall-github-app` installs it, then `recall init --advanced --reconfigure` asks again",
		"is unavailable: recall-github-app-fake isn't on PATH", "Answer [2]: ",
		"No default: `gh api user` didn't print your login"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	s := setKeys(t, h.home)
	if len(s.Review.Credentials.Command) != 0 || len(s.Review.Assignees) != 0 {
		t.Errorf("command %v, assignees %v", s.Review.Credentials.Command, s.Review.Assignees)
	}
}

// Each non-default answer sets its key; an effort the runner doesn't take
// is refused, and a model with no price says so on the summary.
func TestInitAdvancedAnswers(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGHLogin(t, "you")
	setGitHubApp(t, true)
	keys := plainPR + enter + "2" + enter + "other, you" + enter + "2" + enter +
		"sonnet-9" + enter + "none" + enter + "low" + enter + // map: kiro's none is refused
		"haiku" + enter + enter + enter + "max" + enter +
		"gitleaks stdin --redact --no-banner" + enter +
		"every day" + enter + "0 9 * * *" + enter + noNow + enter // timer: a bad schedule is refused
	out := h.runInit(t, keys, "--advanced")
	for _, want := range []string{`"none" is refused: the claude runner takes low, medium, high, xhigh, max`,
		"observe with model sonnet-9; price unknown for model sonnet-9", "turn redaction off",
		"Redaction: off (archive-chats.redact = false)",
		`"every day" is refused: schedule wants 5 fields, got 2`, "run `recall sync` on the cron schedule `0 9 * * *`"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "price unknown for model haiku") {
		t.Errorf("haiku has a price:\n%s", out)
	}
	s := setKeys(t, h.home)
	if len(s.Review.Credentials.Command) != 0 || strings.Join(s.Review.Assignees, ",") != "other,you" || s.Archive.Redact {
		t.Errorf("command %v, assignees %v, redact %v", s.Review.Credentials.Command, s.Review.Assignees, s.Archive.Redact)
	}
	l := s.Learn
	if l.ObserveModel != "sonnet-9" || l.ObserveEffort != "low" || l.ProposeModel != "haiku" || l.ProposeEffort != "" ||
		l.ApplyModel != "sonnet" || l.ApplyEffort != "max" || l.Check != "gitleaks stdin --redact --no-banner" {
		t.Errorf("learn = %+v", l)
	}
	if got := s.Recur.Jobs[config.SyncJob].Schedule; got != "0 9 * * *" {
		t.Errorf("timer schedule = %q", got)
	}
	data, _ := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile))
	if strings.Contains(string(data), "apply_model") || strings.Contains(string(data), "propose_effort") {
		t.Errorf("Enter wrote a default:\n%s", data)
	}
}

// Unchecking a detected agent turns it off, and the runner follows the
// agent left on.
func TestInitAdvancedTurnsAgentOff(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Uncheck claude, the first row; branch review asks no bot or assignee.
	out := h.runInit(t, enters(3)+" "+enter+enters(9)+noNow+enter, "--advanced")
	for _, want := range []string{"stop archiving and observing claude sessions", "Model for observe?\n", "Answer [auto]: ",
		"The kiro runner's levels: none, low, medium, high, xhigh, max; Enter passes no --effort."} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Open pull requests as a bot?") || strings.Contains(out, "Assign pull requests to?") {
		t.Errorf("branch review asked the pull request questions:\n%s", out)
	}
	s := setKeys(t, h.home)
	_, claude := s.Harnesses[config.HarnessClaude]
	_, kiro := s.Harnesses[config.HarnessKiro]
	if claude || !kiro || s.Learn.Runner != config.HarnessKiro {
		t.Errorf("claude %v, kiro %v, runner %q", claude, kiro, s.Learn.Runner)
	}
}

// A key a file sets isn't asked; --reconfigure asks it again.
func TestInitAdvancedSkipsSetKeys(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nobserve_model = \"haiku\"\n")
	out := h.runInit(t, enters(3)+enters(9)+noNow+enter, "--advanced")
	if strings.Contains(out, "Model for observe?") || !strings.Contains(out, "Model for propose?") {
		t.Errorf("asked a set key:\n%s", out)
	}
	out = h.runInit(t, enters(3)+enters(10)+noNow+enter, "--advanced", "--reconfigure")
	if !strings.Contains(out, "Model for observe?\n") || !strings.Contains(out, "Answer [haiku]: ") {
		t.Errorf("--reconfigure didn't ask the model again:\n%s", out)
	}
}

// A value under a renamed key is the default --advanced offers, so Enter
// keeps it under the new name.
func TestInitAdvancedOffersRenamedValue(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[learn]\nmap_model = \"haiku\"\nreduce_effort = \"high\"\n")
	out := h.runInit(t, enters(3)+enters(10)+noNow+enter, "--advanced", "--reconfigure")
	if !strings.Contains(out, "Model for observe?\n") || !strings.Contains(out, "Answer [haiku]: ") {
		t.Errorf("didn't offer the renamed key's value:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Learn.ObserveModel != "haiku" || s.Learn.ProposeEffort != "high" {
		t.Errorf("observe model %q, propose effort %q:\n%s", s.Learn.ObserveModel, s.Learn.ProposeEffort, out)
	}
}

// The default --advanced offers is the value that wins by file rank,
// under either name.
func TestInitAdvancedOffersRankedRenamedValue(t *testing.T) {
	for name, tc := range map[string]struct{ base, drop, want string }{
		"old name outranks": {"[learn]\nobserve_model = \"opus\"\n", "[learn]\nmap_model = \"haiku\"\n", "haiku"},
		"new name outranks": {"[learn]\nmap_model = \"haiku\"\n", "[learn]\nobserve_model = \"opus\"\n", "opus"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newInitHome(t, vetSessions)
			writeConfig(t, h.home, tc.base)
			drop := filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile)
			if err := os.MkdirAll(filepath.Dir(drop), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(drop, []byte(tc.drop), 0o644); err != nil {
				t.Fatal(err)
			}
			out := h.runInit(t, enters(3)+enters(10)+noNow+enter, "--advanced", "--reconfigure")
			if !strings.Contains(out, "Model for observe?\n") || !strings.Contains(out, "Answer ["+tc.want+"]: ") {
				t.Errorf("didn't offer %s:\n%s", tc.want, out)
			}
		})
	}
}

// A new observe model under --reconfigure observes every session again,
// and the window question counts it.
func TestInitAdvancedSurveyFollowsModel(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.runInit(t, enters(3)+"2"+enter+"2"+enter+enter)
	if h.runner.maps != 6 {
		t.Fatalf("first init observed %d", h.runner.maps)
	}
	h.runner.maps = 0
	// q1, q2, timer; agents, redaction, map model, then the rest; 30 days, next sync, go
	out := h.runInit(t, enters(3)+enters(2)+"haiku"+enter+enters(7)+"2"+enter+"2"+enter+enter, "--advanced", "--reconfigure")
	if !strings.Contains(out, "the last 30 days: 6 observe call(s)") || !strings.Contains(out, "on haiku") {
		t.Errorf("the window question doesn't count the new model:\n%s", out)
	}
	if h.runner.maps != 6 {
		t.Errorf("observed %d", h.runner.maps)
	}
}

// With claude unchecked, the window question counts only the agents left on.
func TestInitAdvancedSurveyFollowsAgents(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enters(3)+" "+enter+enters(9)+"2"+enter+"2"+enter+enter, "--advanced")
	if strings.Contains(out, "6 observe call(s)") || !strings.Contains(out, "the last 30 days: nothing to observe") {
		t.Errorf("the window question counts claude's sessions:\n%s", out)
	}
	if h.runner.maps != 0 {
		t.Errorf("observed %d", h.runner.maps)
	}
}

// Each agent's box shows its state; under --reconfigure, checking one a
// file turned off turns it on.
func TestInitAdvancedReconfigureAgentState(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, h.home, "[harness.kiro]\nenabled = false\n")
	out := h.runInit(t, enters(3)+enter+enters(9)+noNow+enter, "--advanced", "--reconfigure")
	if !strings.Contains(out, "> [x] claude\n  [ ] kiro") {
		t.Errorf("boxes don't show the state:\n%s", out)
	}
	if _, on := setKeys(t, h.home).Harnesses[config.HarnessKiro]; on {
		t.Error("leaving kiro unchecked turned it on")
	}
	h.runInit(t, enters(3)+"\x1b[B "+enter+enter+enters(9)+noNow+enter, "--advanced", "--reconfigure")
	if _, on := setKeys(t, h.home).Harnesses[config.HarnessKiro]; !on {
		t.Error("checking kiro didn't turn it on")
	}
}

// Typing none declines the assignee gh found.
func TestInitAdvancedAssigneeNone(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGHLogin(t, "you")
	setGitHubApp(t, false)
	out := h.runInit(t, plainPR+enters(2)+"none"+enter+enters(9)+noNow+enter, "--advanced")
	if !strings.Contains(out, "Enter for you, or none for no assignee.") {
		t.Errorf("help doesn't say how to decline:\n%s", out)
	}
	if s := setKeys(t, h.home); len(s.Review.Assignees) != 0 {
		t.Errorf("assignees = %v", s.Review.Assignees)
	}
}

// Unchecking every agent turns each off, and nothing is left to observe.
func TestInitAdvancedEveryAgentOff(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, enters(3)+" "+enter+enters(9)+"2"+enter+"2"+enter+enter, "--advanced")
	if !strings.Contains(out, "stop archiving and observing claude sessions") || !strings.Contains(out, "nothing to observe") {
		t.Errorf("output:\n%s", out)
	}
	if !strings.Contains(out, "runner: claude, learn.runner's default for the enabled harnesses; ") || strings.Contains(out, "isn't enabled here") {
		t.Errorf("runner line:\n%s", out)
	}
	if s := setKeys(t, h.home); len(s.Harnesses) != 0 || h.runner.maps != 0 {
		t.Errorf("harnesses %v, observed %d", s.Harnesses, h.runner.maps)
	}
}

// With no terminal, --advanced --dry-run takes each default without
// asking gh, and writes nothing.
func TestInitAdvancedDryRunNoTerminal(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGHLogin(t, "you")
	setGitHubApp(t, true)
	writeConfig(t, h.home, "[learn]\nreview = \"pr\"\n")
	before := snapshot(t, h.home)
	out := h.dryRun(t, "--advanced")
	if !strings.Contains(out, "open pull requests as the bot recall-github-app-fake supplies a credential for") || strings.Contains(out, "assign each pull request") {
		t.Errorf("dry run:\n%s", out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("dry run wrote %v", got)
	}
	if pathExists(filepath.Join(filepath.Dir(h.gh), "gh-api-called")) {
		t.Error("dry run with no terminal ran gh api user")
	}
}

// On launchd the schedule question refuses what launchd can't install.
func TestInitAdvancedLaunchdSchedule(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.setGHLogin(t, "you")
	setGitHubApp(t, true)
	fakeInitLaunchctl(t)
	initScheduler = "launchd"
	out := h.runInit(t, plainPR+enters(11)+"*/2 0-23 * * *"+enter+"0 9 * * *"+enter+noNow+enter, "--advanced")
	if !strings.Contains(out, `"*/2 0-23 * * *" is refused: schedule "*/2 0-23 * * *" expands to 720 launchd intervals`) {
		t.Errorf("launchd took */2 0-23:\n%s", out)
	}
	if got := setKeys(t, h.home).Recur.Jobs[config.SyncJob].Schedule; got != "0 9 * * *" {
		t.Errorf("timer schedule = %q", got)
	}
}

// No timer, or a timer command a file already sets, means no schedule
// question.
func TestInitAdvancedNoScheduleQuestion(t *testing.T) {
	for name, tc := range map[string]struct{ config, keys string }{
		"timer no":    {"", enter + "2" + enter + "2" + enter},
		"command set": {"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n", enter + "2" + enter},
	} {
		t.Run(name, func(t *testing.T) {
			h := newInitHome(t, vetSessions)
			h.setGHLogin(t, "you")
			setGitHubApp(t, true)
			if tc.config != "" {
				dir := filepath.Join(h.home, ".config", "recall")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.config), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out := h.runInit(t, tc.keys+enters(11)+noNow+enter, "--advanced")
			if strings.Contains(out, "When should the timer run") {
				t.Errorf("asked for a schedule:\n%s", out)
			}
		})
	}
}

// Unchecking the agent a file names as the runner, with one agent left,
// writes that agent without a question.
func TestInitAdvancedRunnerTurnedOff(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, h.home, "[learn]\nrunner = \"claude\"\n")
	out := h.runInit(t, enters(3)+" "+enter+enters(9)+noNow+enter, "--advanced")
	if strings.Contains(out, runnerQuestion) {
		t.Errorf("asked with one agent left:\n%s", out)
	}
	if !strings.Contains(out, `runner: kiro, as init sets it, in place of "claude" set before; `) {
		t.Errorf("no replaced runner line:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", "90-set.local.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "runner = 'kiro'") {
		t.Errorf("drop-in doesn't set the runner:\n%s", data)
	}
}

// The model questions offer the chosen runner's names and levels.
func TestInitAdvancedRunnerSetsModels(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, enters(4)+"2"+enter+enters(9)+noNow+enter, "--advanced")
	for _, want := range []string{runnerQuestion + "\n", "Model for observe?\n", "Answer [auto]: ",
		"The kiro runner's levels: none, low, medium, high, xhigh, max; Enter passes no --effort."} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if l := setKeys(t, h.home).Learn; l.Runner != "kiro" {
		t.Errorf("runner = %q", l.Runner)
	}
}
