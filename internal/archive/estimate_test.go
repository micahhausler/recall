package archive

import (
	"math"
	"os"
	"path/filepath"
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

func TestCleanupDaysReadsSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if got := CleanupDays(path); got != 30 {
		t.Errorf("missing file: %d, want the 30-day default", got)
	}
	os.WriteFile(path, []byte(`{"cleanupPeriodDays": 400}`), 0o644)
	if got := CleanupDays(path); got != 400 {
		t.Errorf("got %d, want 400", got)
	}
	os.WriteFile(path, []byte(`not json`), 0o644)
	if got := CleanupDays(path); got != 30 {
		t.Errorf("bad json: %d, want 30", got)
	}
}

// The weekly size averages over cleanupPeriodDays, not the oldest file.
func TestEstimateWeekly(t *testing.T) {
	tr := newTree(t)
	now := time.Now()
	tr.touch("p/a.jsonl", now.AddDate(0, 0, -200), strings.Repeat("x", 5000))
	tr.touch("p/b.jsonl", now, strings.Repeat("y", 5000))
	settings := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(settings, []byte(`{"cleanupPeriodDays": 30}`), 0o644)
	w, err := EstimateWeekly(tr.harness(t), settings, now)
	if err != nil {
		t.Fatal(err)
	}
	if w.Files != 2 || w.Sessions != 2 || w.Days != 30 || w.Packed <= 0 || math.Abs(w.Bytes-w.Packed/(30.0/7)) > 1e-6 {
		t.Errorf("weekly = %+v", w)
	}
}

func TestEstimateNothingToEstimate(t *testing.T) {
	tr := newTree(t)
	if _, err := EstimateWeekly(tr.harness(t), "", time.Now()); err == nil {
		t.Error("an empty source estimated")
	}
}
