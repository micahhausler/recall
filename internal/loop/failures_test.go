package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/model"
)

// brokenRunner fails every call whose input holds "broken".
type brokenRunner struct{ calls []string }

func (r *brokenRunner) Run(_ context.Context, _ model.Call, input string) (string, model.Usage, error) {
	r.calls = append(r.calls, input)
	if strings.Contains(input, "broken") {
		return "", model.Usage{}, errors.New("the model can't read this one")
	}
	return "Observation[correction]: Run go vet first.\n", model.Usage{}, nil
}

// Sessions that keep failing to map go last, then are held, so they never
// stop a pass from reaching older sessions.
func TestFailingSessionsDontBlockOlderOnes(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	sessions := map[string]string{}
	for i := range 3 {
		sessions[fmt.Sprintf("bad-%d", i)] = stubSession(fmt.Sprintf("broken %d", i), ts)
	}
	for i := 3; i < 5; i++ {
		sessions[fmt.Sprintf("good-%d", i)] = stubSession(fmt.Sprintf("fine %d", i), ts)
	}
	f := newFixture(t, sessions)
	f.env.Settings.Learn.ObserveWorkers = 1
	now := f.env.Clock.Now()
	for i, id := range []string{"bad-0", "bad-1", "bad-2", "good-3", "good-4"} {
		f.setMtime(t, id, now.Add(-time.Duration(i+1)*time.Hour))
	}
	ctx := context.Background()
	fresh := 0
	pass := func() (ObserveResult, *brokenRunner) {
		t.Helper()
		// A new healthy session, so each pass has a model call succeed.
		fresh++
		if err := os.WriteFile(filepath.Join(f.h.dir, fmt.Sprintf("fresh-%d.jsonl", fresh)), []byte(stubSession(fmt.Sprintf("fine fresh %d", fresh), ts)), 0o644); err != nil {
			t.Fatal(err)
		}
		f.setMtime(t, fmt.Sprintf("fresh-%d", fresh), now.Add(-10*time.Hour))
		r := &brokenRunner{}
		p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: r, Since: now.AddDate(0, 0, -30)})
		if err != nil {
			t.Fatal(err)
		}
		res, err := p.Execute(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res, r
	}

	// The three newest fail, and the streak stops the first pass.
	if res, _ := pass(); res.Failed != 3 || res.Observed != 0 {
		t.Fatalf("first pass = %+v, want 3 failed and the streak stop", res)
	}
	failures, err := LoadFailures(f.env.Home)
	if err != nil || len(failures) != 3 {
		t.Fatalf("failures = %v, %v; want the three recorded", failures, err)
	}
	// The next pass reaches the older sessions first.
	if res, _ := pass(); res.Observed != 4 || res.Failed != 3 {
		t.Fatalf("second pass = %+v, want the older two and two fresh observed", res)
	}
	pass()
	pass()
	failures, _ = LoadFailures(f.env.Home)
	if got := failures["stub/bad-0 @laptop-a"]; got.Tries != MaxSessionTries || !got.Held() || !strings.Contains(got.Err, "can't read") {
		t.Fatalf("bad-0 = %+v, want held after %d tries", got, MaxSessionTries)
	}
	// Held sessions cost no call; the one call is the fresh session's.
	res, r := pass()
	if res.Held != 3 || len(r.calls) != 1 {
		t.Errorf("held pass = %+v with %d call(s), want 3 held and one call", res, len(r.calls))
	}
	// A held session whose content changes is tried again.
	if err := os.WriteFile(filepath.Join(f.h.dir, "bad-0.jsonl"), []byte(sessions["bad-0"]+stubSession("broken again", ts)), 0o644); err != nil {
		t.Fatal(err)
	}
	f.setMtime(t, "bad-0", now.Add(-time.Hour))
	if res, _ := pass(); res.Held != 2 || res.Failed != 1 {
		t.Errorf("after a change = %+v, want bad-0 tried again", res)
	}
}

// down fails every call.
type down struct{}

func (down) Run(context.Context, model.Call, string) (string, model.Usage, error) {
	return "", model.Usage{}, errors.New("the service is down")
}

// A pass in which no model call succeeds, like an outage, counts no try,
// even with sessions answered from the cache.
func TestOutageCountsNoTry(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	f := newFixture(t, map[string]string{"old": stubSession("fine", ts)})
	ctx := context.Background()
	since := f.env.Clock.Now().AddDate(0, 0, -30)
	run := func(r model.Runner) {
		t.Helper()
		p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: r, Since: since})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Execute(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
	run(&brokenRunner{}) // old is now cached
	if err := os.WriteFile(filepath.Join(f.h.dir, "new.jsonl"), []byte(stubSession("fine too", ts)), 0o644); err != nil {
		t.Fatal(err)
	}
	for range MaxSessionTries + 1 {
		run(down{})
	}
	failures, _ := LoadFailures(f.env.Home)
	if got := failures["stub/new @laptop-a"]; got.Err == "" || got.Tries != 0 || got.Held() {
		t.Errorf("new = %+v, want recorded with no try counted", got)
	}
}

// A failing session the window no longer holds is forgotten.
func TestFailuresLeaveWithTheWindow(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	f := newFixture(t, map[string]string{"s1": stubSession("broken", ts)})
	ctx := context.Background()
	for _, since := range []time.Time{f.env.Clock.Now().AddDate(0, 0, -30), f.env.Clock.Now()} {
		p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: &brokenRunner{}, Since: since})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Execute(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if failures, _ := LoadFailures(f.env.Home); since.Equal(f.env.Clock.Now()) && len(failures) != 0 {
			t.Errorf("failures = %v, want none once the session left the window", failures)
		}
	}
}

// An unreadable record of failures warns, and the pass goes on.
func TestUnreadableFailuresWarn(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	f := newFixture(t, map[string]string{"s1": stubSession("fine", ts)})
	path := config.ObserveFailuresPath(f.env.Home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: &brokenRunner{}, Since: f.env.Clock.Now().AddDate(0, 0, -30)})
	if err != nil {
		t.Fatalf("plan = %v, want a warning", err)
	}
	if res, err := p.Execute(ctx, nil); err != nil || res.Observed != 1 {
		t.Errorf("pass = %+v, %v", res, err)
	}
}
