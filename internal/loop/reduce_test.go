package loop

import (
	"context"
	"testing"

	"github.com/micahhausler/recall/internal/harness"
)

// The reducer reads the window it is given and keeps retirement on learn.retire_days.
func TestReducerTakesTheWindow(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	for _, w := range []Window{{}, {Days: 365}, {All: true}} {
		r, _, err := (&inputs{env: f.env, st: f.st}).newReducer(ctx, nil, w)
		if err != nil {
			t.Fatal(err)
		}
		if r.WindowDays != w.Days || r.AllWindow != w.All || r.RetireDays != 90 {
			t.Errorf("window %+v: reducer window %d, all %v, retire %d", w, r.WindowDays, r.AllWindow, r.RetireDays)
		}
	}
}

type sessionsCount struct {
	stubHarness
	n *int
}

func (h sessionsCount) Sessions() ([]harness.SessionFile, error) {
	*h.n++
	return h.stubHarness.Sessions()
}

// A replay's loader lists the sessions once, however many it loads.
func TestSessionLoaderListsOnce(t *testing.T) {
	f := newFixture(t, map[string]string{
		"s1": stubSession("one", "2026-11-18T10:00:00Z"),
		"s2": stubSession("two", "2026-11-18T11:00:00Z"),
	})
	n := 0
	f.env.Harnesses = []harness.Harness{sessionsCount{f.h, &n}}
	load := sessionLoader(f.env)
	for _, id := range []string{"s1", "s2", "gone"} {
		evs, ok := load("stub", id)
		if ok != (id != "gone") || ok && evs[0].Text == "" {
			t.Errorf("%s: ok %v, events %v", id, ok, evs)
		}
	}
	if n != 1 {
		t.Errorf("Sessions() called %d times, want 1", n)
	}
}
