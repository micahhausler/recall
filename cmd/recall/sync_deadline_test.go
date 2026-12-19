package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
)

// A sync with no time left for proposals marks no try, so the next sync
// proposes.
func TestProposeStepWithNoTimeLeftMarksNoTry(t *testing.T) {
	h := newInitHome(t, vetSessions)
	h.runInit(t, enter+enter+enter+enter+"2"+enter+enter)
	step := func(ctx context.Context) string {
		env, err := initEnv()
		if err != nil {
			t.Fatal(err)
		}
		env.clk = &clock.Fake{T: time.Now().Add(time.Hour)}
		var res string
		out := captureStdout(t, func() { res, _ = proposeStep(ctx, env, h.runner, false) })
		return res + ": " + out
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	other := h.runner.other
	if got := step(done); !strings.HasPrefix(got, resultNotRun) || h.runner.other != other {
		t.Errorf("propose with no time left = %s (%d model calls)", got, h.runner.other-other)
	}
	tried := filepath.Join(h.home, ".local", "state", "recall", "hook-learn-tried.stamp")
	if _, err := os.Stat(tried); err == nil {
		t.Error("a try was marked though nothing ran")
	}
	if got := step(context.Background()); !strings.HasPrefix(got, resultOK) || h.runner.other == other {
		t.Errorf("the next sync's propose = %s", got)
	}
}
