package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files and docs/commands.md")

// checkGolden compares got with testdata/name, or rewrites it under -update.
func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs (go test -run %s -update rewrites it)\ngot:\n%s\nwant:\n%s", name, t.Name(), got, want)
	}
}

// changed lists the paths added, changed, or removed between two snapshots.
func changed(before, after map[string]fileState) []string {
	var out []string
	for path, v := range after {
		if b, ok := before[path]; !ok || b != v {
			out = append(out, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

func writeConfig(t *testing.T, home, text string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "recall")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The summary of a fresh Claude Code machine on a local store.
func TestInitSummaryFreshFS(t *testing.T) {
	h := newInitHome(t, vetSessions)
	before := snapshot(t, h.home)
	out := h.dryRun(t)
	checkGolden(t, "init-summary-fresh-fs.golden", out)
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--dry-run wrote %v", got)
	}
	if h.runner.maps+h.runner.other != 0 {
		t.Errorf("the summary called the model %d time(s)", h.runner.maps+h.runner.other)
	}
}

// A machine joining a store another machine proposes for.
func TestInitSummaryJoinsClaimedStore(t *testing.T) {
	h := newInitHome(t, vetSessions)
	st := filepath.Join(h.home, "recall-store", "learn")
	if err := os.MkdirAll(st, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st, "reducer"), []byte("laptop-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, h.home)
	out := h.dryRun(t)
	checkGolden(t, "init-summary-join.golden", out)
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--dry-run wrote %v", got)
	}
}

// A Kiro-only machine: the same timer, and the Kiro power.
func TestInitSummaryKiroOnly(t *testing.T) {
	h := newInitHome(t, nil)
	rec := fakeKiroCLI(t, recordingKiroCLI)
	writeConfig(t, h.home, "[harness.claude]\nenabled = false\n\n[harness.kiro]\n")
	before := snapshot(t, h.home)
	out := h.dryRun(t)
	checkGolden(t, "init-summary-kiro.golden", out)
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--dry-run wrote %v", got)
	}
	if _, err := os.Stat(filepath.Join(rec, "args")); !os.IsNotExist(err) {
		t.Errorf("--dry-run ran kiro-cli: %v", err)
	}
}

// Claude Code and Kiro both enabled: with no terminal, the runner question
// takes its default, claude, and the plan writes it.
func TestInitSummaryTwoAgents(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, h.home)
	out := h.dryRun(t)
	checkGolden(t, "init-summary-two-agents.golden", out)
	if !strings.Contains(out, "runner: claude, as init sets it; observe, propose, and apply call claude, and kiro sessions are only archived and observed\n") {
		t.Errorf("no runner line:\n%s", out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--dry-run wrote %v", got)
	}
}

// A machine with only Codex sessions enables codex and pins its runner.
func TestInitSummaryCodexOnly(t *testing.T) {
	h := newInitHome(t, nil)
	if err := os.RemoveAll(filepath.Join(h.home, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.home, ".codex", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A fake codex first on PATH, so the summary never finds a real one.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// recur.env drops TMPDIR entries; move it so bin stays.
	t.Setenv("TMPDIR", t.TempDir())
	before := snapshot(t, h.home)
	out := h.dryRun(t)
	checkGolden(t, "init-summary-codex.golden", out)
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("--dry-run wrote %v", got)
	}
}

// The summary writes to its writer and nowhere else.
func TestWriteInitSummaryTouchesNothing(t *testing.T) {
	home := t.TempDir()
	c, err := config.Load(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, home)
	var b bytes.Buffer
	writeInitSummary(&b, &initSummary{home: home, s: s, setFile: filepath.Join(home, "config.d", config.SetFile),
		storeNew: true, contexts: []initContext{{path: filepath.Join(home, ".claude", "CLAUDE.md")}}})
	if got := changed(before, snapshot(t, home)); len(got) != 0 {
		t.Errorf("writeInitSummary wrote %v", got)
	}
	if strings.Contains(b.String(), home) {
		t.Errorf("the summary prints the home directory instead of ~:\n%s", b.String())
	}
}

// The summary names the directory a review branch lands in.
func TestInitSummaryNamesTheGitDir(t *testing.T) {
	const home = "/home/you"
	s := &config.Settings{Learn: config.LearnSettings{Review: "branch"}}
	for gitDir, want := range map[string]string{"": "  - ~/.git/: a review branch", home + "/.dotfiles": "  - ~/.dotfiles/: a review branch"} {
		var b bytes.Buffer
		writeInitSummary(&b, &initSummary{home: home, s: s, proposeNow: true,
			contexts: []initContext{{path: home + "/.claude/CLAUDE.md", root: home, gitDir: gitDir}}})
		if !strings.Contains(b.String(), want) {
			t.Errorf("summary lacks %q:\n%s", want, b.String())
		}
	}
}

// On a terminal, init asks once; n writes nothing and y writes.
func TestInitConfirms(t *testing.T) {
	h := newInitHome(t, vetSessions)
	before := snapshot(t, h.home)
	answers := enter + enter + enter + "5" + enter
	out := h.runInit(t, answers+"n"+enter)
	if !strings.Contains(out, "Good to go? [Y/n] ") || !strings.Contains(out, "init: nothing changed") {
		t.Errorf("no confirmation, or no refusal:\n%s", out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("an answer of n wrote %v", got)
	}
	if code, out, _ := h.runInitCode(t, true, answers); code != 1 || !strings.Contains(out, "init: no answer; nothing changed") {
		t.Errorf("end of input exited %d:\n%s", code, out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("end of input wrote %v", got)
	}
	out = h.runInit(t, answers+"y"+enter)
	if _, err := os.Stat(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile)); err != nil {
		t.Errorf("an answer of y wrote no config: %v\n%s", err, out)
	}
}

// Ctrl-C at a question restores the terminal and changes nothing.
func TestInitInterrupted(t *testing.T) {
	h := newInitHome(t, vetSessions)
	before := snapshot(t, h.home)
	code, out, _ := h.runInitCode(t, true, enter+"\x03")
	if code != 130 || !strings.Contains(out, "init: interrupted; nothing changed") {
		t.Errorf("Ctrl-C exited %d:\n%s", code, out)
	}
	if in, restored := h.raw.Counts(); in != 2 || restored != 2 {
		t.Errorf("raw mode entered %d, restored %d; want 2 each", in, restored)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("Ctrl-C wrote %v", got)
	}
}

// With no terminal plain init says to run it in one, and writes nothing.
func TestInitNeedsATerminal(t *testing.T) {
	h := newInitHome(t, vetSessions)
	before := snapshot(t, h.home)
	code, out, errText := h.runInitCode(t, false, "")
	if code == 0 || !strings.Contains(errText, "run `recall init` in a terminal") || strings.Contains(out, "Good to go?") {
		t.Errorf("no terminal exited %d:\n%s%s", code, out, errText)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("no terminal wrote %v", got)
	}
}

// Every path a real init writes is one the summary's Writes section names,
// or under a directory it names, and every path named is written.
func TestInitSummaryNamesEveryFile(t *testing.T) {
	for name, keys := range map[string]string{"now": freshDefaults, "not now": enter + enter + enter + "5" + enter + enter} {
		t.Run(name, func(t *testing.T) {
			h := newInitHome(t, vetSessions)
			before := snapshot(t, h.home)
			out := h.runInit(t, keys)
			named := writesNamed(t, out)
			written := changed(before, snapshot(t, h.home))
			if (name == "now") != (h.runner.maps > 0) {
				t.Fatalf("%s made %d observe call(s)", name, h.runner.maps)
			}
			t.Logf("init wrote %d path(s); the summary names %v", len(written), named)
			covers := func(n, rel string) bool {
				return rel == n || strings.HasSuffix(n, "/") && strings.HasPrefix(rel, n)
			}
			for _, path := range written {
				rel := tilde(path, h.home)
				hit := false
				for _, n := range named {
					// A directory created on the way to a named path.
					if covers(n, rel) || strings.HasPrefix(n, rel+"/") || rel == "~" {
						hit = true
						break
					}
				}
				if !hit {
					t.Errorf("init wrote %s, which the summary doesn't name", rel)
				}
			}
			for _, n := range named {
				hit := false
				for _, path := range written {
					if covers(n, tilde(path, h.home)) || covers(n, tilde(path, h.home)+"/") {
						hit = true
						break
					}
				}
				if !hit {
					t.Errorf("the summary names %s, which init didn't write", n)
				}
			}
			if !strings.Contains(out, "your crontab: adds the line for the timer") {
				t.Errorf("the summary doesn't name the crontab:\n%s", out)
			}
		})
	}
}

// writesNamed is every ~ path in the summary's Writes section; a directory
// ends in a slash.
func writesNamed(t *testing.T, out string) []string {
	t.Helper()
	summary, _, _ := strings.Cut(out, "\nUndo:")
	_, writes, ok := strings.Cut(summary, "\nWrites:\n")
	if !ok {
		t.Fatalf("no Writes section:\n%s", out)
	}
	var named []string
	for _, word := range strings.FieldsFunc(writes, func(r rune) bool { return r == ' ' || r == '\n' || r == ',' }) {
		if strings.HasPrefix(word, "~/") {
			named = append(named, strings.TrimSuffix(word, ":"))
		}
	}
	return named
}

// A store another machine claimed keeps its claim, even with a leftover
// hooks.learn_every from an older init: this machine observes only.
func TestInitSummaryForeignClaimWithLearnEvery(t *testing.T) {
	h := newInitHome(t, vetSessions)
	claimStore(t, h.home, "laptop-b")
	writeConfig(t, h.home, "[hooks]\nlearn_every = 7\n")
	out := h.dryRun(t)
	checkGolden(t, "init-summary-foreign-claim.golden", out)
	for _, bad := range []string{"becomes the store's proposing machine", "review branch", "propose and one apply", "reducer: names"} {
		if strings.Contains(out, bad) {
			t.Errorf("summary says %q with laptop-b's claim:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "laptop-b is this store's proposing machine") {
		t.Errorf("summary doesn't name laptop-b:\n%s", out)
	}
	out = h.runInit(t, enter+enter+enter+enter)
	if h.runner.other != 0 || strings.Contains(out, "proposals: ") {
		t.Errorf("a machine under laptop-b's claim proposed:\n%s", out)
	}
	if claim, _ := os.ReadFile(filepath.Join(h.home, "recall-store", "learn", "reducer")); string(claim) != "laptop-b\n" {
		t.Errorf("claim = %q", claim)
	}
}

func claimStore(t *testing.T, home, host string) {
	t.Helper()
	dir := filepath.Join(home, "recall-store", "learn")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "reducer"), []byte(host+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An S3 store on the first machine: what leaves, the claim key, and undo.
func TestInitSummaryS3(t *testing.T) {
	home := t.TempDir()
	c := loadText(t, "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-123456789012-us-west-2-an\"\nprofile = \"recall-run\"\n")
	a := config.DefaultAnswers()
	a.Store, a.Review = "", "pr"
	plan, notes := config.Fresh(c, a, "")
	s, err := c.With(plan).Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	sum := &initSummary{home: home, s: s, plan: plan, notes: notes, window: "30d", sched: []schedChange{{"add", config.SyncJob}}, scheduler: "cron",
		setFile: filepath.Join(home, ".config", "recall", "config.d", config.SetFile), newClaim: true, proposes: true, storeLater: true,
		contexts: []initContext{{path: filepath.Join(home, ".claude", "CLAUDE.md"), root: filepath.Join(home, ".claude")}},
		sessions: sessionEstimate{observe: 10, judge: 2}, pace: sessionEstimate{owned: 12, observe: 10, judge: 2}}
	var b bytes.Buffer
	writeInitSummary(&b, sum)
	checkGolden(t, "init-summary-s3.golden", b.String())
	for _, want := range []string{"s3://chat-archive-123456789012-us-west-2-an/learn/reducer", "with profile recall-run",
		"delete s3://chat-archive-123456789012-us-west-2-an/learn/reducer", "pull requests"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("summary misses %q:\n%s", want, b.String())
		}
	}
}

func loadText(t *testing.T, text string) *config.Config {
	t.Helper()
	base := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(base, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(base)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// With redaction off, the screen says so.
func TestInitSummaryRedactionOff(t *testing.T) {
	h := newInitHome(t, vetSessions)
	writeConfig(t, h.home, "[archive-chats]\nredact = false\n")
	out := h.dryRun(t)
	if !strings.Contains(out, "Redaction: off (archive-chats.redact = false)") || strings.Contains(out, "Redaction: on") {
		t.Errorf("redaction off:\n%s", out)
	}
	if strings.Contains(out, "full text, redacted,") {
		t.Errorf("redaction off, but the screen says the model input is redacted:\n%s", out)
	}
}

// With no config, a stored observation has a secret-shaped token replaced.
func TestObservationsRedactByDefault(t *testing.T) {
	h := newInitHome(t, map[string]string{"sess-a": "run go vet before you say it's done"})
	token := "gh" + "p_" + strings.Repeat("a1B2", 9)
	env, err := initEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !env.settings.Archive.Redact {
		t.Fatal("redaction is off by default")
	}
	fake := &model.Fake{Response: "Observation[correction]: Push with " + token + " only after asking.\n"}
	env.runner = fake
	ctx := context.Background()
	cutoff, _ := parseSince("30d", env.clk.Now())
	p, err := loop.PlanObserve(ctx, env.loop(), loop.ObserveOptions{Runner: fake, Since: cutoff})
	if err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() {
		if res, err := p.Execute(ctx, nil); err != nil || res.Failed > 0 {
			t.Fatalf("observe: %v, %d failed", err, res.Failed)
		}
	})
	if len(fake.Calls) != 1 {
		t.Fatalf("observe calls = %d, want 1", len(fake.Calls))
	}
	found := false
	err = filepath.WalkDir(filepath.Join(h.home, "recall-store"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), token) {
			t.Errorf("%s keeps the token", path)
		}
		if strings.Contains(string(data), "[REDACTED:github-token]") {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Error("no stored observation carries the redaction marker")
	}
}

// With no config, a week's tarball has a secret-shaped token replaced.
func TestArchiveRedactsByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RECALL_CONFIG", "")
	token := "gh" + "p_" + strings.Repeat("a1B2", 9)
	dir := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := archive.Week{Year: 2026, Num: 45}
	start, _ := w.Bounds(time.Local)
	line, _ := json.Marshal(map[string]any{"type": "user", "timestamp": start.Add(time.Hour).UTC().Format(time.RFC3339),
		"message": map[string]string{"role": "user", "content": "push with " + token}})
	path := filepath.Join(dir, "s.jsonl")
	if err := os.WriteFile(path, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	when := start.Add(time.Hour)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	tarball := filepath.Join(t.TempDir(), "week.tar.zst")
	code, out, errText := capture(t, "archive", "build", "2026-W45", tarball)
	if code != 0 {
		t.Fatalf("archive build exited %d: %s%s", code, out, errText)
	}
	if !strings.Contains(out, "redacted 1 secret-shaped token(s)") {
		t.Errorf("output = %q", out)
	}
	f, err := os.Open(tarball)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for name, text := range tarMembers(t, f) {
		if strings.Contains(text, token) {
			t.Errorf("%s keeps the token", name)
		}
		if strings.HasSuffix(name, "s.jsonl") && !strings.Contains(text, "[REDACTED:") {
			t.Errorf("%s has no redaction marker: %s", name, text)
		}
	}
}

// tarMembers decodes a tar.zst into name -> content.
func tarMembers(t *testing.T, r io.Reader) map[string]string {
	t.Helper()
	dec, err := zstd.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	tr := tar.NewReader(dec)
	got := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = string(data)
	}
}
