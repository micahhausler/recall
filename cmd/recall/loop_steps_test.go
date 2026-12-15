package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/loop"
)

// recorded is f's loop Env with every event kept, by type name.
func recorded(f *hookFixture) (*loop.Env, *[]string) {
	var got []string
	env := f.env.loop()
	env.Out, env.Log = io.Discard, io.Discard
	env.Report = func(ev loop.Event) { got = append(got, strings.TrimPrefix(fmt.Sprintf("%T", ev), "loop.")) }
	return env, &got
}

// reduced maps one session and reduces it into a run directory.
func reduced(t *testing.T, f *hookFixture) string {
	t.Helper()
	ctx := context.Background()
	f.transcript(t, "sess-vet", f.clk.T.Add(-8*time.Hour))
	if code := learnMap(ctx, f.env, f.runner, "30d", 0, false, false, 0); code != 0 {
		t.Fatalf("learn map = %d", code)
	}
	env, _ := recorded(f)
	res, err := loop.Reduce(ctx, env, loop.ReduceOptions{Runner: f.runner})
	if err != nil {
		t.Fatal(err)
	}
	return res.Dir
}

// runDir writes a run directory holding files.
func runDir(t *testing.T, f *hookFixture, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(learnStateRoot(f.env), "2026-11-18")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Apply and Run report their steps in the order recall prints them, and
// settle only a run they applied or found nothing in.
func TestApplyAndRunEventOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup returns the run directory to apply, or "" to run the loop.
		setup         func(t *testing.T, f *hookFixture) string
		want          []string
		done, already bool
	}{
		{"already applied", func(t *testing.T, f *hookFixture) string {
			return runDir(t, f, map[string]string{"proposals.md": "## Proposals\n", "apply.json": "{}\n"})
		}, []string{"AlreadyApplied"}, false, true},
		{"nothing to apply", func(t *testing.T, f *hookFixture) string {
			return runDir(t, f, map[string]string{"proposals.md": "## Proposals\n"})
		}, []string{"Planned", "NothingToApply", "Applied"}, true, false},
		{"unplaced", func(t *testing.T, f *hookFixture) string {
			f.env.settings.Learn.Skills = filepath.Join(f.home, "skills")
			return runDir(t, f, map[string]string{"proposals.md": "## Proposals\n\n### skill: Ask first\n- name: ask-first\n- evidence: c-0001\n"})
		}, []string{"Planned", "NothingToApply", "Applied", "Unplaced"}, false, false},
		{"applied", reduced, []string{"Planned", "Applied"}, true, false},
		{"ledger save fails", func(t *testing.T, f *hookFixture) string {
			dir := reduced(t, f)
			edit := f.editor.Apply
			f.editor.Apply = func(input string, dirs []string) (string, error) {
				// A directory where the ledger goes fails its save.
				path := config.LedgerPath(f.home)
				if err := os.Remove(path); err != nil {
					return "", err
				}
				if err := os.Mkdir(path, 0o755); err != nil {
					return "", err
				}
				return edit(input, dirs)
			}
			return dir
		}, []string{"Planned", "LedgerSaveFailed", "Applied"}, true, false},
		{"run with no proposals", func(*testing.T, *hookFixture) string { return "" },
			[]string{"RulesSynced", "Reduced", "NoProposals"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHookFixture(t)
			dir := tc.setup(t, f)
			st, _, err := openStore(context.Background(), f.env)
			if err != nil {
				t.Fatal(err)
			}
			before, err := st.List(context.Background(), "ledger/")
			if err != nil {
				t.Fatal(err)
			}
			env, got := recorded(f)
			var done, already bool
			if dir == "" {
				var res loop.RunResult
				res, err = loop.Run(context.Background(), env, loop.ReduceOptions{Runner: f.runner})
				done = res.Done
			} else {
				var res loop.ApplyResult
				res, err = loop.Apply(context.Background(), env, dir, false)
				done, already = res.Done, res.Already
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(*got, tc.want) || done != tc.done || already != tc.already {
				t.Errorf("events %v, done %v, already %v; want %v, %v, %v", *got, done, already, tc.want, tc.done, tc.already)
			}
			if tc.name == "ledger save fails" {
				after, err := st.List(context.Background(), "ledger/")
				if err != nil || len(after) != len(before) {
					t.Errorf("store ledger versions %d, then %d (%v); want no publish", len(before), len(after), err)
				}
			}
		})
	}
}

// A reduce whose ledger publish is denied reports its proposals, then
// returns the publish error.
func TestReduceReportsBeforeTheDeniedPublish(t *testing.T) {
	f := newHookFixture(t)
	f.env.settings.Store.Kind = "denying"
	deniedPrefixes = []string{"ledger/"}
	t.Cleanup(func() { deniedPrefixes = nil })
	env, got := recorded(f)
	_, err := loop.Reduce(context.Background(), env, loop.ReduceOptions{Runner: f.runner})
	if err == nil || !strings.Contains(err.Error(), "publishing the rule ledger") || !strings.Contains(err.Error(), "docs/store.md") {
		t.Fatalf("err = %v, want the publish error naming the grants", err)
	}
	if n := len(*got); n == 0 || (*got)[n-1] != "Reduced" {
		t.Errorf("events = %v, want Reduced last", *got)
	}
}

// learnReduce reads the window --window names: a session older than
// learn.retire_days is a candidate only under a wider window.
func TestLearnReduceTakesTheWindow(t *testing.T) {
	f := newHookFixture(t)
	ctx := context.Background()
	f.transcript(t, "sess-old", f.clk.T.AddDate(0, 0, -200))
	if code := learnMap(ctx, f.env, f.runner, "all", 0, false, false, 0); code != 0 {
		t.Fatalf("learn map = %d", code)
	}
	for in, want := range map[string]bool{"": false, "365d": true, "all": true} {
		w, err := parseWindow(in)
		if err != nil {
			t.Fatal(err)
		}
		var code int
		out := captureStdout(t, func() { code = learnReduce(ctx, f.env, f.runner, "", true, w, false) })
		if code != 0 {
			t.Fatalf("--window %q: learn reduce = %d", in, code)
		}
		if got := strings.Contains(out, "Candidate["); got != want {
			t.Errorf("--window %q: the 200-day-old session is a candidate: %v, want %v", in, got, want)
		}
	}
}
