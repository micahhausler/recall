package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// setWidth makes stdoutWidth n for the test.
func setWidth(t *testing.T, n int) {
	t.Helper()
	old := stdoutWidth
	stdoutWidth = func() int { return n }
	t.Cleanup(func() { stdoutWidth = old })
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
		sessions: sessionEstimate{observe: 10, judge: 2}, pace: sessionEstimate{owned: 12, observe: 10, judge: 2}, width: stdoutWidth()}
	var b bytes.Buffer
	out := wrapOut(&b)
	writeInitSummary(out, sum)
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "init-summary-s3.80.golden", b.String())
	for _, l := range strings.Split(b.String(), "\n") {
		if len(l) > 79 && !strings.Contains(l, "s3://") && !strings.Contains(l, "`") {
			t.Errorf("line %q is %d long", l, len(l))
		}
	}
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
	for _, l := range strings.Split(own, "\n") {
		switch {
		case l == "{":
			inJSON = true
		case l == "}":
			inJSON = false
		}
		if len(l) <= 79 || inJSON || strings.HasPrefix(l, "       ") || strings.Contains(l, "`") || strings.Contains(l, "s3://") || strings.Contains(l, "/home/") || strings.Contains(l, "/var/") {
			continue
		}
		t.Errorf("line %q is %d long", l, len(l))
	}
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
