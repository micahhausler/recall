package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/adapters"
)

// The weekly estimate averages each agent over the days it keeps a
// session: Claude Code's 30, and everything on disk for Codex.
func TestS3WeeklyUsesEachAgentsRetention(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for _, src := range []string{config.DefaultSource(config.HarnessClaude, home), config.DefaultSource(config.HarnessCodex, home)} {
		for name, when := range map[string]time.Time{"old.jsonl": now.AddDate(0, 0, -365), "new.jsonl": now} {
			path := filepath.Join(src, "p", name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Repeat(name, 1000)), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	base := filepath.Join(home, ".config", "recall", "config.toml")
	if err := os.MkdirAll(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, []byte("[harness.claude]\n[harness.codex]\n"), 0o644); err != nil {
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
	hs, err := adapters.Enabled(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		days float64
	}{{config.HarnessClaude, 30}, {config.HarnessCodex, 365}} {
		var env *archiveEnv
		for _, h := range hs {
			if h.Name() == tc.name {
				env = &archiveEnv{home: home, settings: s, harnesses: hs[:0:0], clk: &clock.Fake{T: now}}
				env.harnesses = append(env.harnesses, h)
			}
		}
		if env == nil {
			t.Fatalf("%s isn't enabled", tc.name)
		}
		w, err := archive.EstimateWeekly(env.harnesses[0], 0, now)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := s3Weekly(env), w.Packed/(tc.days/7); math.Abs(got-want) > 1e-6 {
			t.Errorf("%s: weekly %f, want %f over %v days", tc.name, got, want, tc.days)
		}
	}
}
