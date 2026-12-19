package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A run that printed more than status's tail window still has a last run.
func TestLastJobRunLongOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recall-sync.log")
	var b strings.Builder
	b.WriteString("=== 2026-11-09T12:00:00Z start recall-sync: recall sync\n=== 2026-11-09T12:01:00Z exit 0\n")
	b.WriteString("=== 2026-11-16T12:00:00Z start recall-sync: recall sync\n")
	for b.Len() < 80<<10 {
		b.WriteString("[1/900] observed claude/laptop-a/0000: 0 observation(s), 0 rule hit(s) (1200 in, 12 out)\n")
	}
	b.WriteString("=== 2026-11-16T12:40:00Z exit 3\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	when, note, ok := lastJobRun(path)
	if !ok || when.Format("2006-01-02") != "2026-11-16" || note != ", exit 3" {
		t.Errorf("lastJobRun = %v, %q, %v; want the 2026-11-16 run and its exit 3", when, note, ok)
	}
}
