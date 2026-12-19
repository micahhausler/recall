package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Help and every command's usage print testdata's text on stdout and exit 0.
func TestHelpGoldens(t *testing.T) {
	tempHome(t, "")
	cases := []struct {
		args   []string
		golden string
	}{
		{[]string{"--help"}, "help.txt"},
		{[]string{"-h"}, "help.txt"},
		{[]string{"help"}, "help.txt"},
		{[]string{"help", "bogus"}, "help.txt"},
		{[]string{"--help", "--all"}, "help-all.txt"},
		{[]string{"-h", "--all"}, "help-all.txt"},
		{[]string{"help", "--all"}, "help-all.txt"},
		{[]string{"archive", "build", "-h"}, "archive.usage.txt"},
		{[]string{"learn", "map", "-h"}, "learn.usage.txt"},
		{[]string{"learn", "rules", "sync", "--help"}, "learn.usage.txt"},
		{[]string{"config", "show", "-h"}, "config.usage.txt"},
		{[]string{"config", "set", "-h"}, "config.usage.txt"},
		{[]string{"config", "doctor", "-h"}, "config-doctor.usage.txt"},
		{[]string{"recur", "sync", "-h"}, "recur.usage.txt"},
		{[]string{"help", "config", "doctor"}, "config-doctor.usage.txt"},
	}
	for name := range commandAudience {
		g := name + ".usage.txt"
		cases = append(cases,
			struct {
				args   []string
				golden string
			}{[]string{name, "-h"}, g},
			struct {
				args   []string
				golden string
			}{[]string{name, "--help"}, g},
			struct {
				args   []string
				golden string
			}{[]string{"help", name}, g})
	}
	written := map[string]bool{}
	for _, tc := range cases {
		code, out, errText := capture(t, tc.args...)
		if code != 0 || errText != "" {
			t.Errorf("recall %v = %d, stderr %q; want 0 and nothing on stderr", tc.args, code, errText)
		}
		if *updateGolden && written[tc.golden] {
			if want, _ := os.ReadFile(filepath.Join("testdata", tc.golden)); out != string(want) {
				t.Errorf("recall %v differs from %s", tc.args, tc.golden)
			}
			continue
		}
		written[tc.golden] = true
		checkGolden(t, tc.golden, out)
	}
}

// Bare recall and an unknown command print plain help on stderr and exit 2.
func TestBareAndUnknown(t *testing.T) {
	tempHome(t, "")
	help, err := os.ReadFile(filepath.Join("testdata", "help.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if code, out, errText := capture(t); code != 2 || out != "" || errText != string(help) {
		t.Errorf("recall = %d, %q, %q", code, out, errText)
	}
	want := "recall: unknown command \"bogus\"\n\n" + string(help)
	if code, out, errText := capture(t, "bogus", "--x"); code != 2 || out != "" || errText != want {
		t.Errorf("recall bogus = %d, %q, %q", code, out, errText)
	}
	if code, _, errText := capture(t, "--all"); code != 2 || !strings.HasPrefix(errText, "recall: unknown command \"--all\"\n") {
		t.Errorf("recall --all = %d, %q", code, errText)
	}
	if code, out, _ := capture(t, "--version"); code != 0 || !strings.HasPrefix(out, "recall ") || strings.Count(out, "\n") != 1 {
		t.Errorf("recall --version = %d, %q", code, out)
	}
	if code, _, _ := capture(t, "-v"); code != 2 {
		t.Errorf("recall -v = %d, want 2: no shorthand", code)
	}
}

// Where cobra's parsing differs from the flag package's, each case
// behaves as decided.
func TestParsingDifferences(t *testing.T) {
	tempHome(t, "host = \"laptop-a\"\n")
	usage := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", name+".usage.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, tc := range []struct {
		args    []string
		code    int
		errText string
	}{
		{[]string{"archive", "-lookback", "2"}, 2, "recall: unknown shorthand flag: 'l' in -lookback\n" + usage("archive")},
		{[]string{"sync", "--bogus"}, 2, "recall: unknown flag: --bogus\n" + usage("sync")},
		{[]string{"config", "doctor", "--bogus"}, 2, "recall: unknown flag: --bogus\n" + usage("config-doctor")},
		{[]string{"lint", "a.md", "--memory"}, 2, "recall: lint --memory takes no files; it reads each harness's own memory\n"},
		{[]string{"archive", "upload"}, 2, "recall: archive takes no argument \"upload\"\n" + usage("archive")},
		{[]string{"archive", "--dry-run", "extra"}, 2, "recall: archive takes no argument \"extra\"\n" + usage("archive")},
		{[]string{"archive", "--lookback", "0"}, 2, "recall: --lookback must be at least 1\n"},
		{[]string{"init", "extra"}, 2, "recall: init takes no argument \"extra\"\n" + usage("init")},
		{[]string{"observe", "extra"}, 2, "recall: observe takes no argument \"extra\"\n" + usage("observe")},
		{[]string{"propose", "--window", "x"}, 2, "recall: --window \"x\": want a day count like 365d, or all\n" + usage("propose")},
		{[]string{"status", "extra"}, 2, usage("status")},
		{[]string{"config"}, 2, usage("config")},
		{[]string{"config", "bogus"}, 2, usage("config")},
		{[]string{"config", "get"}, 2, usage("config")},
		{[]string{"config", "set", "k"}, 2, usage("config")},
		{[]string{"config", "show", "extra"}, 2, usage("config")},
		{[]string{"hook"}, 2, usage("hook")},
		{[]string{"hook", "bogus"}, 2, usage("hook")},
		{[]string{"extension"}, 2, usage("extension")},
		{[]string{"learn"}, 2, usage("learn")},
		{[]string{"learn", "bogus"}, 2, usage("learn")},
		{[]string{"learn", "rules"}, 2, usage("learn")},
		{[]string{"archive", "build", "2026-W45"}, 2, usage("archive")},
		{[]string{"archive-chats", "bogus"}, 2, usage("archive-chats")},
		{[]string{"recur", "bogus"}, 2, usage("recur")},
		{[]string{"config", "get", "learn.nope"}, 1, ""},
	} {
		lc, ac := recordExec(t)
		code, _, errText := capture(t, tc.args...)
		if code != tc.code || errText != tc.errText {
			t.Errorf("recall %v = %d, %q; want %d, %q", tc.args, code, errText, tc.code, tc.errText)
		}
		if code != 0 && len(*lc)+len(*ac) != 0 {
			t.Errorf("recall %v ran %v %v", tc.args, *lc, *ac)
		}
	}
}

// Flags parse wherever they sit, in every pflag spelling, and -- ends them.
func TestFlagSpellings(t *testing.T) {
	lc, ac := recordExec(t)
	for _, args := range [][]string{
		{"observe", "--idle", "0", "--dry-run=false", "--since=7d"},
		{"learn", "--since", "7d", "map"},
		{"archive-chats", "build", "--dry-run", "--", "--x", "y"},
		{"archive", "--lookback=2"},
	} {
		if code, _, errText := capture(t, args...); code != 0 {
			t.Errorf("recall %v = %d, %q", args, code, errText)
		}
	}
	wantL := []learnCall{
		{"map", learnOpts{since: "7d"}},
		{"map", learnOpts{since: "7d"}},
	}
	if !reflect.DeepEqual(*lc, wantL) {
		t.Errorf("learn calls = %+v, want %+v", *lc, wantL)
	}
	wantA := []archiveCall{
		{"build", archiveOpts{dryRun: true}, []string{"--x", "y"}},
		{"run", archiveOpts{lookback: 2}, []string{}},
	}
	if !reflect.DeepEqual(*ac, wantA) {
		t.Errorf("archive calls = %+v, want %+v", *ac, wantA)
	}
}

// A repeated --skills-dir keeps each value whole, commas included.
func TestSkillsDirKeepsCommas(t *testing.T) {
	for _, name := range []string{"lint", "skills"} {
		c, _, err := newRoot().Find([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.ParseFlags([]string{"--skills-dir", "a", "--skills-dir", "b,c"}); err != nil {
			t.Fatal(err)
		}
		got, err := c.Flags().GetStringArray("skills-dir")
		if err != nil || !reflect.DeepEqual(got, []string{"a", "b,c"}) {
			t.Errorf("%s --skills-dir = %q, %v", name, got, err)
		}
	}
}

// A step's exit code reaches the shell unchanged.
func TestExitCodesPassThrough(t *testing.T) {
	old := learnExec
	t.Cleanup(func() { learnExec = old })
	for _, want := range []int{0, 1, 2} {
		learnExec = func(string, learnOpts) int { return want }
		if code, _, _ := capture(t, "learn", "age"); code != want {
			t.Errorf("learn age = %d, want %d", code, want)
		}
	}
	oldR := recurExec
	t.Cleanup(func() { recurExec = oldR })
	var quiet []bool
	recurExec = func(cmd string, rest []string, q bool, scheduler, self string) (int, error) {
		quiet = append(quiet, q)
		if cmd == "check" {
			return 1, nil
		}
		return 0, nil
	}
	if code, _, _ := capture(t, "recur", "check"); code != 1 {
		t.Errorf("recur check with drift = %d, want 1", code)
	}
	capture(t, "recur", "sync", "--quiet")
	capture(t, "recur", "--quiet")
	capture(t, "recur")
	if want := []bool{false, true, true, false}; !reflect.DeepEqual(quiet, want) {
		t.Errorf("recur --quiet seen as %v, want %v", quiet, want)
	}
}

// config set parses no flags, so a value may start with a dash.
func TestConfigSetTakesDashValue(t *testing.T) {
	tempHome(t, "")
	code, _, errText := capture(t, "config", "set", "learn.check", "-x")
	if code != 0 || errText != "" {
		t.Errorf("config set learn.check -x = %d, %q; want the value taken as a value", code, errText)
	}
}

// A cross-key problem still writes, with a warning.
func TestConfigSetWarnsCrossKey(t *testing.T) {
	tempHome(t, "")
	if code, _, errText := capture(t, "config", "set", "learn.retire_days", "abc"); code != 2 || !strings.Contains(errText, "wants an integer") {
		t.Errorf("config set learn.retire_days abc = %d, %q; want a refusal", code, errText)
	}
	code, out, errText := capture(t, "config", "set", "store.kind", `"s3"`)
	if code != 0 || !strings.Contains(out, "wrote store.kind") || !strings.HasPrefix(errText, "recall: warning: ") {
		t.Errorf("config set store.kind s3 = %d, %q, %q; want a write and a warning", code, out, errText)
	}
}

// A config that won't load after the write fails the set.
func TestConfigSetFailsUnloadable(t *testing.T) {
	tempHome(t, "host = \n")
	code, out, errText := capture(t, "config", "set", "learn.retire_days", "8")
	if code != 2 || !strings.Contains(out, "wrote learn.retire_days") || !strings.Contains(errText, "config.toml") {
		t.Errorf("config set on a broken config = %d, %q, %q; want the write and a failure", code, out, errText)
	}
}

// config set says when a file loaded after its drop-in still wins.
func TestConfigSetWarnsWhenALaterFileWins(t *testing.T) {
	home := tempHome(t, "host = \"laptop-a\"\n")
	later := filepath.Join(home, "config.d", "machine.toml")
	if err := os.MkdirAll(filepath.Dir(later), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(later, []byte("[learn]\nretire_days = 30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errText := capture(t, "config", "set", "learn.retire_days", "8")
	if code != 0 || !strings.Contains(out, "wrote learn.retire_days") {
		t.Fatalf("config set = %d, %q, %q", code, out, errText)
	}
	if !strings.Contains(errText, "config.d/machine.toml:2 also sets learn.retire_days") {
		t.Errorf("stderr = %q, want a warning that names the later file and line", errText)
	}
	if _, got, _ := capture(t, "config", "get", "learn.retire_days"); got != "30\n" {
		t.Errorf("config get = %q, want the later file's 30", got)
	}
	if _, _, errText := capture(t, "config", "set", "learn.budget", "500"); errText != "" {
		t.Errorf("stderr = %q for a key only the drop-in sets, want nothing", errText)
	}
}
