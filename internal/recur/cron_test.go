package recur

import (
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// A schedule's fields may be split by any whitespace; the crontab line
// holds them on one line.
func TestCronScheduleWhitespace(t *testing.T) {
	for _, sched := range []string{"0 12 * * 1\n", "0 12\n* * 1", "  0\t12 * *  1 "} {
		read := fakeCrontab(t, userTab)
		s := testSetup(t.TempDir())
		j := map[string]config.Job{"a": {Name: "a", Schedule: sched, Command: "x"}}
		syncCron(t, s, j, false)
		got, _ := read()
		want := "0 12 * * 1 RECALL_CONFIG=/cfg/config.toml /x/bin/recall recur run a\n"
		if !strings.Contains(got, "\n"+want) {
			t.Errorf("schedule %q: crontab = %q, want the line %q", sched, got, want)
		}
		if plan, _ := syncCron(t, s, j, false); len(plan) != 0 {
			t.Errorf("schedule %q: second sync plan = %v", sched, plan)
		}
	}
}
