package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// No test reaches a real CLI: init's model check pings only an injected
// runner.
func init() {
	initModelCheck = func(ctx context.Context, env *archiveEnv) (bool, error) {
		if env.runner == nil {
			return false, nil
		}
		return pingRunner(ctx, env)
	}
}

// Init sends the runner one test prompt on the observe model, then
// observes.
func TestInitModelCheckAnswers(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.runInit(t, freshDefaults)
	if len(h.runner.pings) != 1 || h.runner.pings[0].Model != "sonnet" {
		t.Errorf("pings = %+v, want one on the observe model", h.runner.pings)
	}
	check := strings.Index(out, "model: claude answered a test prompt")
	backfill := strings.Index(out, "backfill: observing 6 session(s)")
	if check < 0 || backfill < check || h.runner.maps != 6 {
		t.Errorf("check at %d, backfill at %d, %d maps:\n%s", check, backfill, h.runner.maps, out)
	}
}

// A runner that doesn't answer warns, skips the backfill, and init still
// exits 0.
func TestInitModelCheckFails(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.runner.pingErr = errors.New("not signed in: " + h.home + "/.claude\nsecond line")
	out := h.runInit(t, freshDefaults)
	want := "warning: claude didn't answer a test prompt (not signed in: ~/.claude); check that claude is signed in and takes learn.observe_model, then run `recall observe`"
	if !strings.Contains(out, want) || strings.Contains(out, "second line") {
		t.Errorf("want %q in:\n%s", want, out)
	}
	if h.runner.maps != 0 || strings.Contains(out, "backfill:") {
		t.Errorf("the backfill ran after a failed check: %d maps:\n%s", h.runner.maps, out)
	}
	if !strings.Contains(out, "recall observe --since 30d && recall propose") {
		t.Errorf("no observe step in Next:\n%s", out)
	}
}

// --dry-run names the test prompt and sends none.
func TestInitModelCheckDryRun(t *testing.T) {
	h := newInitHome(t, vetSessions)
	out := h.dryRun(t)
	if !strings.Contains(out, "one short test prompt goes to the model through claude, to check it answers") {
		t.Errorf("no test prompt line:\n%s", out)
	}
	if len(h.runner.pings) != 0 {
		t.Errorf("--dry-run pinged %d time(s)", len(h.runner.pings))
	}
}

// A machine with only Kiro sessions runs the loop through Kiro and pins
// it; a Claude Code machine leaves learn.runner to its default.
func TestInitKiroOnlyPinsRunner(t *testing.T) {
	h := newInitHome(t, nil)
	if err := os.RemoveAll(filepath.Join(h.home, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := h.dryRun(t)
	for _, want := range []string{"runner: kiro, as init sets it, so it stays if claude is enabled later; observe, propose, and apply call kiro-cli\n", "90-set.local.toml: harness.kiro.enabled, learn.runner,"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}

	h = newInitHome(t, nil)
	if out := h.dryRun(t); strings.Contains(out, "learn.runner, ") || !strings.Contains(out, "runner: claude, learn.runner's default") {
		t.Errorf("a Claude Code machine:\n%s", out)
	}
}

// No prompt sent, no success line.
func TestInitModelCheckNotSent(t *testing.T) {
	h := newInitHome(t, vetSessions)
	old := initModelCheck
	t.Cleanup(func() { initModelCheck = old })
	initModelCheck = func(context.Context, *archiveEnv) (bool, error) { return false, nil }
	out := h.runInit(t, freshDefaults)
	if strings.Contains(out, "answered a test prompt") || !strings.Contains(out, "backfill: observing") {
		t.Errorf("no ping sent:\n%s", out)
	}
}
