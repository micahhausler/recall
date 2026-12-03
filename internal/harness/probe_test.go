package harness

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeTimesOut(t *testing.T) {
	script := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 60 &\nsleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	timedOut, err := Probe{CLI: script, Timeout: 200 * time.Millisecond}.Run(context.Background(), func(r io.Reader) error {
		_, err := io.ReadAll(r)
		return err
	})
	if !timedOut || err != nil {
		t.Errorf("timedOut, err = %v, %v; want a timeout and a clean read", timedOut, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("returned after %s", d)
	}
}
