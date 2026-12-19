package archive

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/store"
)

// After weeks were cut in local time, the first UTC-cut week still holds
// every file the last local-cut week left out, east or west of UTC.
func TestFirstUTCWeekAfterLocalWeeksDropsNothing(t *testing.T) {
	for _, zone := range []string{"Asia/Tokyo", "America/Los_Angeles", "UTC"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Skip(err)
		}
		_, localEnd := Week{2026, 44}.Bounds(loc)
		start, end := Week{2026, 45}.CutSpan(loc)
		if start.After(localEnd) {
			t.Errorf("%s: W45 starts at %s, after the local W44 ended at %s", zone, start, localEnd)
		}
		if _, utcEnd := (Week{2026, 45}).Span(); !end.Equal(utcEnd) {
			t.Errorf("%s: W45 ends at %s, not the UTC Monday", zone, end)
		}
		tr := newTree(t)
		// After local Monday, before UTC Monday, in Tokyo; inside W45 elsewhere.
		tr.touch("p/edge.jsonl", localEnd.Add(time.Hour), "edge")
		st := store.NewMem()
		ctx := context.Background()
		if err := st.PutIfAbsent(ctx, "claude/box/2026/W44.tar.zst", strings.NewReader("cut in local time")); err != nil {
			t.Fatal(err)
		}
		r, out, _ := runner(t, tr, st)
		r.Loc = loc
		if _, err := r.Run(ctx, 2, true, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "2026-W45: would upload 1 files") {
			t.Errorf("%s: the file at the week edge isn't in W45:\n%s", zone, out)
		}
	}
}

// The week a run checks is the last complete UTC week.
func TestRecentWeeksReadsUTC(t *testing.T) {
	// Monday 08:00 in Tokyo is still Sunday in UTC.
	tokyo := time.FixedZone("JST", 9*3600)
	got := RecentWeeks(1, time.Date(2026, 11, 9, 8, 0, 0, 0, tokyo))
	if got[0] != (Week{2026, 44}) {
		t.Errorf("RecentWeeks = %v, want 2026-W44", got)
	}
}
