package archive

import (
	"math"
	"strings"
	"testing"
	"time"
)

// A year of weekly uploads, kept, at S3 Standard.
func TestYearCost(t *testing.T) {
	if got, want := YearCost(gib, 0.023), 52*0.023; math.Abs(got-want) > 1e-9 {
		t.Errorf("year cost = %f, want %f", got, want)
	}
}

// The weekly size averages over the harness's retention, not the oldest
// file, and over every file for a harness that keeps its sessions.
func TestEstimateWeekly(t *testing.T) {
	tr := newTree(t)
	now := time.Now()
	tr.touch("p/a.jsonl", now.AddDate(0, 0, -365), strings.Repeat("x", 5000))
	tr.touch("p/b.jsonl", now, strings.Repeat("y", 5000))
	for _, c := range []struct{ keep, days int }{{30, 30}, {0, 365}} {
		w, err := EstimateWeekly(tr.harness(t), c.keep, now)
		if err != nil {
			t.Fatal(err)
		}
		if w.Files != 2 || w.Sessions != 2 || math.Round(w.Days) != float64(c.days) || w.Packed <= 0 || math.Abs(w.Bytes-w.Packed/(w.Days/7)) > 1e-6 {
			t.Errorf("keep %d: weekly = %+v", c.keep, w)
		}
	}
}

func TestEstimateNothingToEstimate(t *testing.T) {
	tr := newTree(t)
	if _, err := EstimateWeekly(tr.harness(t), 0, time.Now()); err == nil {
		t.Error("an empty source estimated")
	}
}
