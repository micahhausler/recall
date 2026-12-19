package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/model"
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

// stallFirst holds the first map call until its deadline.
type stallFirst struct {
	*scriptedRunner
	once sync.Once
}

func (r *stallFirst) Run(ctx context.Context, c model.Call, input string) (string, model.Usage, error) {
	stall := false
	if !strings.Contains(input, "# CANDIDATES") {
		r.once.Do(func() { stall = true })
	}
	if stall {
		<-ctx.Done()
		return "", model.Usage{}, ctx.Err()
	}
	return r.scriptedRunner.Run(ctx, c, input)
}

// An observe that runs to its deadline leaves upload and propose their
// own time.
func TestObserveDeadlineLeavesUploadAndProposeTheirTime(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	old := observeDeadline
	observeDeadline = 200 * time.Millisecond
	t.Cleanup(func() { observeDeadline = old })
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	f.transcript(t, "sess-slow", monday.AddDate(0, 0, -2))
	f.transcript(t, "sess-quick", monday.AddDate(0, 0, -3))
	f.env.runner = &stallFirst{scriptedRunner: f.runner}
	code, out, errOut := f.sync(t, false)
	if code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	order(t, out, "observe:", "upload: ", "apply:")
	if strings.Contains(out+errOut, "deadline exceeded") && !strings.Contains(errOut, "observe") {
		t.Errorf("a step after observe ran out of time:\n%s\n%s", out, errOut)
	}
	if reduces(f.runner.calls) != 1 || f.pending(t) != 1 {
		t.Errorf("propose didn't run after the stalled observe: %d reduce(s), %d pending\n%s", reduces(f.runner.calls), f.pending(t), out)
	}
	if n := waiting(t, f.hookFixture); n != 0 {
		t.Errorf("%d objects still wait after sync", n)
	}
}
