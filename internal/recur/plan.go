package recur

import (
	"io"
	"strings"

	"github.com/micahhausler/recall/internal/config"
)

// Change is one job-level difference between the declared jobs and the
// scheduler; Op is add, update, remove, timezone, or rewrite.
type Change struct {
	Op  string
	Job string
	// Off: installed, and a file sets its command and turns it off.
	// Undeclared: installed, and no file declares it.
	Off, Undeclared bool
	// TZ is a timezone change's new value, "" when it is removed.
	TZ string
}

// Plan is what a sync would change, read only.
type Plan struct {
	Actions []Action // as the scheduler printed them
	Changes []Change // one per job; a replaced job is one update
}

// Stale says a sync would change anything.
func (p Plan) Stale() bool { return len(p.Actions) > 0 }

// PlanSync opens the scheduler and asks what a sync of s's jobs would
// change; the Scheduler it returns applies that sync, and is nil when the
// setup or scheduler doesn't open.
func PlanSync(s *config.Settings, scheduler, self, configEnv, home string) (Plan, Scheduler, error) {
	setup, err := LoadSetup(s, self, configEnv, home)
	if err != nil {
		return Plan{}, nil, err
	}
	sched, err := New(scheduler, setup)
	if err != nil {
		return Plan{}, nil, err
	}
	actions, err := sched.Sync(s.Recur.Jobs, true, io.Discard)
	if err != nil {
		return Plan{}, sched, err
	}
	return Plan{Actions: actions, Changes: changes(actions, s.Recur)}, sched, nil
}

// changes folds actions into one Change per job.
func changes(actions []Action, r config.RecurSettings) []Change {
	added, removed := map[string]bool{}, map[string]bool{}
	for _, a := range actions {
		if a.Op == "remove" {
			removed[a.Job] = true
		} else {
			added[a.Job] = true
		}
	}
	var out []Change
	seen := map[string]bool{}
	tz := -1
	for _, a := range actions {
		if v, ok := strings.CutPrefix(a.What, "CRON_TZ="); ok && a.Job == "" {
			if tz < 0 {
				tz = len(out)
				out = append(out, Change{Op: "timezone"})
			}
			if a.Op != "remove" {
				out[tz].TZ = v
			}
			continue
		}
		if a.Op == "rewrite" {
			out = append(out, Change{Op: "rewrite"})
			continue
		}
		if a.Job == "" || seen[a.Job] {
			continue
		}
		seen[a.Job] = true
		c := Change{Op: a.Op, Job: a.Job}
		switch {
		case added[a.Job] && removed[a.Job]:
			c.Op = "update"
		case a.Op == "load":
			c.Op = "add"
		case a.Op == "remove":
			off, ok := r.Off[a.Job]
			c.Off = off.Source.File != ""
			_, on := r.Jobs[a.Job]
			c.Undeclared = !ok && !on
		}
		out = append(out, c)
	}
	return out
}
