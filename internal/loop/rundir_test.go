package loop

import (
	"os"
	"path/filepath"
	"testing"
)

// With the day's first run applied and its -2 sibling reduced but not yet
// applied, the default apply picks the -2 run, not the day's first.
func TestLatestRunPrefersNewestUnapplied(t *testing.T) {
	root := t.TempDir()
	day := filepath.Join(root, "2026-11-19")
	rerun := day + "-2"
	for _, dir := range []string{day, rerun} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "proposals.md"), []byte("## Proposals\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(day, "apply.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LatestRun(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != rerun {
		t.Errorf("LatestRun = %s, want %s", got, rerun)
	}
	// With every run applied, the newest one answers, so an apply by hand
	// still says "already applied" instead of failing.
	if err := os.WriteFile(filepath.Join(rerun, "apply.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err = LatestRun(root); err != nil || got != rerun {
		t.Errorf("LatestRun with every run applied = %s, %v; want %s", got, err, rerun)
	}
}
