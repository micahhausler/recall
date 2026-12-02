package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/wrap"
)

// setWidth makes stdoutWidth n for the test.
func setWidth(t *testing.T, n int) { pinWidth(t, &stdoutWidth, n) }

// setErrWidth makes stderrWidth n for the test.
func setErrWidth(t *testing.T, n int) { pinWidth(t, &stderrWidth, n) }

func pinWidth(t *testing.T, f *func() int, n int) {
	t.Helper()
	old := *f
	*f = func() int { return n }
	t.Cleanup(func() { *f = old })
}

// sameWords: a and b differ only in whitespace.
func sameWords(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}

// checkFits fails each breakable line of s past width; skip sees every line.
func checkFits(t *testing.T, name, s string, width int, skip func(string) bool) {
	t.Helper()
	for _, l := range strings.Split(s, "\n") {
		if skip != nil && skip(l) {
			continue
		}
		if len(l) > width && breakable(l) {
			t.Errorf("%s at %d: line %q is %d long", name, width, l, len(l))
		}
	}
}

// longFixture is a temp home with a short row and two rows too long to
// share a line with their origins.
func longFixture(t *testing.T) {
	t.Helper()
	resetConfigWarnings()
	t.Cleanup(resetConfigWarnings)
	home := tempHome(t, "host = \"laptop-a\"\n[learn]\nreview = \"pr\"\n")
	if err := os.MkdirAll(filepath.Join(home, "config.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	drop := "[keep]\ntargets = [\"~/.claude/CLAUDE.md\", \"~/src/example.com/you/notes/AGENTS.md\", \"~/src/example.com/you/dotfiles/agents/base.md\"]\n" +
		"[recur]\nenv = [\"PATH=/home/you/go/bin:/home/you/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin\"]\n"
	if err := os.WriteFile(filepath.Join(home, "config.d", "50-keep.local.toml"), []byte(drop), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestConfigShowAtWidth(t *testing.T) {
	longFixture(t)
	setWidth(t, 79)
	code, out, _ := capture(t, "config", "show")
	want := `host = "laptop-a"    ~/config.toml:1
keep.targets = ["~/.claude/CLAUDE.md", "~/src/example.com/you/notes/AGENTS.md", "~/src/example.com/you/dotfiles/agents/base.md"]
    ~/config.d/50-keep.local.toml:2
learn.review = "pr"  ~/config.toml:3
recur.env = ["PATH=/home/you/go/bin:/home/you/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"]
    ~/config.d/50-keep.local.toml:4
`
	if code != 0 || out != want {
		t.Errorf("config show at 79 = %d\n%s\nwant\n%s", code, out, want)
	}

	setWidth(t, 0)
	_, out, _ = capture(t, "config", "show")
	if !strings.HasPrefix(out, `host = "laptop-a"`+strings.Repeat(" ", 99)) {
		t.Errorf("config show with no terminal changed its layout:\n%s", out)
	}
}

// In a narrow terminal, rows that fit beside their origins keep two
// columns and the rest put their origins on the next line.
func TestConfigShowStacksWhenNarrow(t *testing.T) {
	showFixture(t)
	setWidth(t, 47)
	_, out, _ := capture(t, "config", "show")
	want := `harness.kiro.enabled = false
    ~/config.d/50-x.local.toml:3
host = "laptop-a"  ~/config.toml:1
learn.observe_workers = 2
    ~/config.d/50-x.local.toml:1
learn.targets = ["~/a.md", "~/b.md"]
    ~/config.toml:5
store.kind = "fs"  ~/config.toml:3
`
	if out != want {
		t.Errorf("config show at 47 =\n%s\nwant\n%s", out, want)
	}

	var b strings.Builder
	writeConfigRows(&b, []configRow{{"host = \"laptop-a\"", "~/config.toml:1"}, {"store.kind = \"fs\"", "~/config.toml:3"}}, 30, "", false)
	if want := "host = \"laptop-a\"\n    ~/config.toml:1\nstore.kind = \"fs\"\n    ~/config.toml:3\n"; b.String() != want {
		t.Errorf("rows with no room for an origin =\n%s\nwant\n%s", b.String(), want)
	}
}

// One long origin stacks only its own row, not the short rows around it.
func TestConfigShowLongOriginKeepsShortRows(t *testing.T) {
	resetConfigWarnings()
	t.Cleanup(resetConfigWarnings)
	home := tempHome(t, "host = \"laptop-a\"\n[learn]\nreview = \"pr\"\n")
	if err := os.MkdirAll(filepath.Join(home, "config.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	drop := "[keep]\ntargets = [\"~/.claude/CLAUDE.md\", \"~/src/example.com/you/notes/AGENTS.md\"]\n"
	if err := os.WriteFile(filepath.Join(home, "config.d", "50-keep-targets-for-every-machine.local.toml"), []byte(drop), 0o644); err != nil {
		t.Fatal(err)
	}
	setWidth(t, 59)
	_, out, _ := capture(t, "config", "show")
	want := `host = "laptop-a"    ~/config.toml:1
keep.targets = ["~/.claude/CLAUDE.md", "~/src/example.com/you/notes/AGENTS.md"]
    ~/config.d/50-keep-targets-for-every-machine.local.toml:2
learn.review = "pr"  ~/config.toml:3
`
	if out != want {
		t.Errorf("config show at 59 =\n%s\nwant\n%s", out, want)
	}
	_, out, _ = capture(t, "config", "show", "--defaults")
	for _, want := range []string{
		"* host = \"laptop-a\"    ~/config.toml:1\n",
		"* keep.targets = [\"~/.claude/CLAUDE.md\", \"~/src/example.com/you/notes/AGENTS.md\"]\n    ~/config.d/50-keep-targets-for-every-machine.local.toml:2\n",
		"* learn.review = \"pr\"  ~/config.toml:3\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("config show --defaults at 59 misses\n%s\nin\n%s", want, out)
		}
	}
}

func TestShowDefaultsAtWidth(t *testing.T) {
	longFixture(t)
	setWidth(t, 79)
	home := os.Getenv("HOME")
	c, err := loadConfig(config.DefaultBase(home))
	if err != nil {
		t.Fatal(err)
	}
	_, out, _ := capture(t, "config", "show", "--defaults")
	if want := "* keep.targets = [\"~/.claude/CLAUDE.md\", \"~/src/example.com/you/notes/AGENTS.md\", \"~/src/example.com/you/dotfiles/agents/base.md\"]\n" +
		"    ~/config.d/50-keep.local.toml:2\n"; !strings.Contains(out, want) {
		t.Errorf("config show --defaults at 79 misses\n%s\nin\n%s", want, out)
	}
	for _, bold := range []bool{false, true} {
		var b strings.Builder
		if err := showDefaults(&b, c, home, "laptop-a", bold, 79); err != nil {
			t.Fatal(err)
		}
		out := b.String()
		mark, on, off := "* ", "", ""
		if bold {
			mark, on, off = "", "\x1b[1m", "\x1b[0m"
		}
		for _, want := range []string{
			on + mark + `host = "laptop-a"    ~/config.toml:1` + off + "\n",
			on + mark + `keep.targets = ["~/.claude/CLAUDE.md", "~/src/example.com/you/notes/AGENTS.md", "~/src/example.com/you/dotfiles/agents/base.md"]` + off + "\n" +
				on + "    ~/config.d/50-keep.local.toml:2" + off + "\n",
			on + mark + `learn.review = "pr"  ~/config.toml:3` + off + "\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("bold %v: --defaults at 79 misses\n%q\nin\n%s", bold, want, out)
			}
		}
	}
}

// The summary at 80 columns continues each bullet under its text.
func TestInitSummaryS3AtWidth(t *testing.T) {
	setWidth(t, 79)
	home := t.TempDir()
	c := loadText(t, "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-123456789012-us-west-2-an\"\nprofile = \"recall-run\"\nregion = \"us-west-2\"\n")
	a := config.DefaultAnswers()
	a.Store, a.Review = "", "pr"
	plan, notes := config.Fresh(c, a, "")
	s, err := c.With(plan).Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	sum := &initSummary{home: home, s: s, plan: plan, notes: notes, window: "30d", sched: []schedChange{{"add", config.SyncJob}}, scheduler: "cron",
		setFile: filepath.Join(home, ".config", "recall", "config.d", config.SetFile), newClaim: true, proposes: true, storeLater: true, mayCreate: true,
		contexts: []initContext{{path: filepath.Join(home, ".claude", "CLAUDE.md"), root: filepath.Join(home, ".claude")}},
		sessions: sessionEstimate{observe: 10, judge: 2}, pace: sessionEstimate{owned: 12, observe: 10, judge: 2}}
	var b bytes.Buffer
	out := wrapOut(&b)
	writeInitSummary(out, sum)
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "init-summary-s3.80.golden", b.String())
	checkFits(t, "summary", b.String(), 79, func(l string) bool {
		return strings.Contains(l, "s3://") || strings.Contains(l, "`")
	})
}

// Init's prose, questions, and next steps wrap; its JSON and commands don't.
func TestInitS3AtWidth(t *testing.T) {
	h := newS3Init(t, vetSessions)
	setWidth(t, 79)
	out := h.runInit(t, s3FirstKeys)
	for _, want := range []string{
		"\nSetting up and running need different permissions, so init asks for two AWS\nprofiles from ~/.aws/config.\n",
		"  1. the last 7 days: 6 observe call(s), about $0.13 (about 22k input tokens on\n     sonnet at",
		"(unavailable: gh isn't signed in; run\n     `gh auth login`, then `recall init --reconfigure`)\n",
		"  - each session observed sends its full text, redacted, to the model through\n    claude\n",
		"Redaction: on. Secret-shaped text (cloud and API keys, private key blocks,\n  credential headers,",
		"  1. Install the plugin, which carries the keep skill and the session-start\n     hook:\n" +
			"       claude plugin marketplace add micahhausler/recall && claude plugin install recall@recall\n",
		"\n{\n  \"Statement\": [\n",
		"\n       recall init --join s3://" + testBucket + "\n",
		"`aws s3api delete-bucket --bucket " + testBucket + " --region us-west-2`",
		"The setup profile needs at least this IAM policy, used once to create the\nbucket and never saved:\n{\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	// Init's own text: up to the confirmation, and the next steps.
	own := out[:strings.Index(out, initConfirmQuestion)] + out[strings.Index(out, "\nNext:"):]
	inJSON := false
	checkFits(t, "init", own, 79, func(l string) bool {
		switch l {
		case "{":
			inJSON = true
		case "}":
			inJSON = false
		}
		return inJSON || strings.HasPrefix(l, "       ") || strings.Contains(l, "`") || strings.Contains(l, "s3://") || strings.Contains(l, "/home/") || strings.Contains(l, "/var/")
	})
}

// The Kiro power's line wraps with init's prose.
func TestInitKiroPowerAtWidth(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	setWidth(t, 40)
	out := h.runInit(t, enter+enter+enter+enter+"5"+enter+enter)
	if !strings.Contains(out, "kiro power: Installed power \"recall\"\n(keep skill)\n") {
		t.Errorf("the kiro power line doesn't wrap at 40:\n%s", out)
	}
}

// A join that can't name the bucket says how to pass it, as one command.
func TestInitS3JoinNoAccountNamesCommand(t *testing.T) {
	h := newS3Init(t, nil)
	h.account = ""
	code, out, _ := h.runInitCode(t, true, "3"+enter+"3"+enter+enter+enter+enter+enter)
	if code != 1 || !strings.Contains(out, "or pass the bucket the first machine printed: `recall init --join s3://<bucket>`") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestHelpAtWidth(t *testing.T) {
	tempHome(t, "")
	for _, tc := range []struct {
		width  int
		args   []string
		golden string
	}{
		{59, []string{"--help"}, "help.60.txt"},
		{59, []string{"--help", "--all"}, "help-all.60.txt"},
		{59, []string{"config", "-h"}, "config.usage.60.txt"},
		{59, []string{"status", "-h"}, "status.usage.60.txt"},
		{79, []string{"--help"}, "help.80.txt"},
	} {
		setWidth(t, tc.width)
		_, out, _ := capture(t, tc.args...)
		checkGolden(t, tc.golden, out)
	}
}

// Wrapped help moves only whitespace, and only an unbreakable word or
// span runs past the width.
func TestHelpWrapsEveryCommand(t *testing.T) {
	tempHome(t, "")
	var cmds [][]string
	for name := range commandAudience {
		cmds = append(cmds, []string{name, "-h"})
	}
	cmds = append(cmds, []string{"--help", "--all"}, []string{"config", "doctor", "-h"})
	for _, args := range cmds {
		setWidth(t, 0)
		_, raw, _ := capture(t, args...)
		for _, w := range []int{39, 59, 79} {
			setWidth(t, w)
			_, out, _ := capture(t, args...)
			name := "recall " + strings.Join(args, " ")
			if !sameWords(out, raw) {
				t.Errorf("%s at %d changed more than whitespace:\n%s", name, w, out)
			}
			checkFits(t, name, out, w, nil)
		}
	}
}

// breakable: l has a space past its indent outside backticks.
func breakable(l string) bool {
	in := false
	for _, r := range strings.TrimSpace(l) {
		switch {
		case r == '`':
			in = !in
		case r == ' ' && !in:
			return true
		}
	}
	return false
}

func TestUsageErrorAtWidth(t *testing.T) {
	tempHome(t, "")
	setErrWidth(t, 59)
	code, out, errText := capture(t, "status", "extra")
	if want := wrap.Help(statusUsage, 59); code != 2 || out != "" || errText != want || errText == statusUsage {
		t.Errorf("recall status extra = %d, %q, stderr\n%s\nwant\n%s", code, out, errText, want)
	}
	_, _, errText = capture(t, "bogus")
	if want := "recall: unknown command \"bogus\"\n\n" + wrap.Help(usage(newRoot(), false), 59); errText != want {
		t.Errorf("recall bogus stderr =\n%s\nwant\n%s", errText, want)
	}
}

func TestCommandsDocIgnoresWidth(t *testing.T) {
	setWidth(t, 59)
	setErrWidth(t, 59)
	TestCommandsDoc(t)
}

func TestStatusAtWidth(t *testing.T) {
	check := func(f *statusFixture, want ...string) {
		t.Helper()
		plain := f.run(t)
		setWidth(t, 59)
		out := f.run(t)
		setWidth(t, 0)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("status at 59 lacks\n%s\nin\n%s", w, out)
			}
		}
		if !sameWords(out, plain) {
			t.Errorf("status at 59 changed more than whitespace:\n%s", out)
		}
		for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if l[0] == ' ' && !strings.HasPrefix(l, strings.Repeat(" ", 11)) {
				t.Errorf("line %q doesn't hang under the value", l)
			}
		}
	}

	f := newStatusFixture(t, "[store]\nkind = \"s3\"\n\n[store.s3]\nbucket = \"example-bucket\"\nregion = \"us-west-2\"\nprofile = \"recall-run\"\n")
	f.deps.loadAWS = func(context.Context, config.S3Settings) (aws.Config, error) {
		return aws.Config{Region: "us-west-2"}, nil
	}
	check(f,
		"proposing: none yet; `recall init --claim` makes this\n           machine the proposing one\n",
		"           account: not named in the config or environment;\n           `recall config doctor` checks the credentials\n           can write\n")

	f = newStatusFixture(t, "[recur.jobs.weekly]\nschedule = \"0 12 * * 1\"\ncommand = \"recall archive && recall observe\"\n")
	f.installJobs(t)
	check(f, "           off:\n           `recall config set recur.jobs.weekly.enabled false`,\n           then `recall recur sync`\n")
}

func TestDoctorAtWidth(t *testing.T) {
	f := newDoctorFixture(t, "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-example\"\n")
	f.deps.goos = "darwin"
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) { return nil, errors.New("no credentials") }
	_, plain := f.run(t, doctorOpts{dryRun: true})
	setWidth(t, 59)
	_, out := f.run(t, doctorOpts{dryRun: true})
	if !sameWords(out, plain) || out == plain {
		t.Errorf("doctor at 59 =\n%s\nunwrapped\n%s", out, plain)
	}
	wantIn(t, out, "- bucket write: not checked; --dry-run writes nothing, and\n  the check writes and deletes\n  s3://chat-archive-example/learn/write-check/laptop-a\n")
	findings := strings.TrimSuffix(out[:strings.Index(out, "recall config doctor:")], "\n")
	checkFits(t, "doctor", findings, 59, nil)
	for _, l := range strings.Split(findings, "\n") {
		if !strings.HasPrefix(l, "- ") && !strings.HasPrefix(l, "  ") {
			t.Errorf("line %q doesn't hang", l)
		}
	}

	f = newDoctorFixture(t, "")
	f.write(t, filepath.Join(filepath.Dir(f.base), "config.d", "50-mine.toml"), doctorKeysTOML)
	var b bytes.Buffer
	f.answer(&b, "\r\r")
	f.deps.ask.Width = stdoutWidth
	runDoctor(context.Background(), &b, f.deps, doctorOpts{})
	wantIn(t, b.String(), "  fix: delete \"learn.ledger\" from\n  ~/.config/recall/config.d/50-mine.toml\n"+
		"  Remove learn.ledger from\r\n  ~/.config/recall/config.d/50-mine.toml? [Y/n] ")
}

func TestReportAtWidth(t *testing.T) {
	setWidth(t, 59)
	r := learn.Report{Cutoff: "2026-11-01", Sessions: 6, Findings: []learn.Finding{{
		Category: "correction", Sessions: 5, First: "2026-11-02", Last: "2026-11-18",
		Text:  "Run go vet before saying a change is done, and say which packages it covered.",
		Quote: "please run go vet before you say it's done, every time, and tell me which packages",
	}}}
	var b bytes.Buffer
	out := wrapOut(&b)
	r.WriteFindings(out, 0)
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	want := "    you said: \"please run go vet before you say it's done,\n    every time, and tell me which packages\"\n"
	if !strings.Contains(b.String(), want) {
		t.Errorf("report at 59 lacks\n%s\nin\n%s", want, b.String())
	}
}

// Init's status lines wrap with its prose.
func TestInitStatusLinesAtWidth(t *testing.T) {
	h := newInitHome(t, vetSessions)
	setWidth(t, 40)
	out := h.runInit(t, freshDefaults)
	wantIn(t, out, "\ntimer: recall-sync runs `recall sync` on\n\"0 12 * * 1\" (cron)\n",
		"\nbackfill: observing 6 session(s) from\nthe last 30 days\n")
}
