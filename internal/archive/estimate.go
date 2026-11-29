package archive

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/harness"
)

const gib = 1 << 30

// YearCost is USD a month after a year of weekly uploads at weeklyBytes,
// with nothing expired.
func YearCost(weeklyBytes, pricePerGB float64) float64 {
	return 52 * weeklyBytes / gib * pricePerGB
}

// CleanupDays reads cleanupPeriodDays from Claude Code's settings file;
// 30 (Claude Code's default) when unset or unreadable.
func CleanupDays(settingsPath string) int {
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return 30
	}
	var s struct {
		CleanupPeriodDays *int `json:"cleanupPeriodDays"`
	}
	if json.Unmarshal(data, &s) != nil || s.CleanupPeriodDays == nil {
		return 30
	}
	return *s.CleanupPeriodDays
}

func human(n float64) string {
	for _, unit := range []string{"B", "KB", "MB", "GB"} {
		if n < 1024 {
			if unit == "B" {
				return fmt.Sprintf("%.0f %s", n, unit)
			}
			return fmt.Sprintf("%.1f %s", n, unit)
		}
		n /= 1024
	}
	return fmt.Sprintf("%.1f TB", n)
}

// S3PricePerGB is S3 Standard's price per GB-month in us-east-1, first
// 50 TB, from the AWS S3 pricing page (aws.amazon.com/s3/pricing),
// checked 2026-11-28. Updated by hand from that page, and applied to
// every region.
const S3PricePerGB = 0.023

// Weekly is one harness's transcripts compressed as an archive builds
// them, averaged per week over what is on disk, capped at Claude Code's
// cleanupPeriodDays.
type Weekly struct {
	Files, Sessions int
	Raw, Packed     float64
	// Bytes is compressed bytes a week; Days the window it averages.
	Bytes float64
	Days  float64
}

// EstimateWeekly compresses every file under h's source once.
func EstimateWeekly(h harness.Harness, claudeSettings string, now time.Time) (Weekly, error) {
	files, err := harness.WalkFiles(h.SourceDir())
	if err != nil {
		return Weekly{}, err
	}
	if len(files) == 0 {
		return Weekly{}, fmt.Errorf("nothing to estimate: no files under %s", h.SourceDir())
	}
	var w Weekly
	oldest := now
	rels := make([]string, 0, len(files))
	for _, f := range files {
		w.Raw += float64(f.Size)
		if f.ModTime.Before(oldest) {
			oldest = f.ModTime
		}
		if strings.HasSuffix(f.Rel, ".jsonl") {
			w.Sessions++
		}
		rels = append(rels, f.Rel)
	}
	w.Files = len(files)
	var packed countWriter
	built, err := Build(filepath.Dir(h.SourceDir()), rels, &packed, Options{})
	if err != nil {
		return Weekly{}, err
	}
	if len(built.Files) == 0 {
		return Weekly{}, fmt.Errorf("nothing to estimate: the files under %s were deleted mid-run", h.SourceDir())
	}
	w.Packed = float64(packed.n)
	w.Days = now.Sub(oldest).Hours() / 24
	if keep := float64(CleanupDays(claudeSettings)); keep < w.Days {
		w.Days = keep
	}
	if w.Days < 7 {
		w.Days = 7
	}
	w.Bytes = w.Packed / (w.Days / 7)
	return w, nil
}

// Human is a byte count in B, KB, MB, GB, or TB.
func Human(n float64) string { return human(n) }

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
