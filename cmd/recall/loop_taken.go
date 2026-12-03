package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/skills"
)

// Names is what's taken on this machine: the skills the runner's harness
// reports for a session started in home, the skill directories of each
// other enabled harness, any extra skill directories, and every slash
// command the runner's harness accepts. Commands are its startup list plus
// the built-ins sessions actually ran, since a headless session doesn't
// list interactive-only commands like /resume.
type Names struct {
	Skills   []skills.Skill
	Commands map[string]bool
}

// Taken is every skill and command name, sorted.
func (n Names) Taken() []string {
	set := map[string]bool{}
	for _, s := range n.Skills {
		set[s.Name] = true
	}
	for c := range n.Commands {
		set[c] = true
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// TakenNames reads the names taken on this machine; extra are more skill
// directories.
func TakenNames(ctx context.Context, env *loop.Env, extra []string, evs []events.Event) (Names, error) {
	n := Names{Commands: map[string]bool{}}
	found, err := skills.Discover(extra)
	if err != nil {
		return n, err
	}
	n.Skills = found
	for _, h := range env.Harnesses {
		if h.Name() != env.Settings.Learn.Runner {
			// Only the runner's CLI runs; another agent's skills come from disk.
			if dirs := config.SkillDirs(h.Name(), env.Home); len(dirs) > 0 {
				if found, err := skills.Discover(dirs); err == nil {
					n.Skills = append(n.Skills, found...)
				}
			}
			continue
		}
		inv, err := h.Inventory(ctx, env.Home)
		if err != nil {
			return n, fmt.Errorf("%s inventory: %w", h.Name(), err)
		}
		for _, name := range inv.Skills {
			n.Skills = append(n.Skills, skills.Skill{Name: name})
		}
		for _, c := range inv.Commands {
			n.Commands[c] = true
		}
	}
	for _, e := range evs {
		if e.Kind == events.BuiltinCommand && e.Skill != "" {
			n.Commands[e.Skill] = true
		}
	}
	return n, nil
}

// ReadEvents reads every enabled harness's sessions on this machine, keeping
// events at or after cutoff (all of them for a zero cutoff).
func ReadEvents(env *loop.Env, cutoff time.Time) ([]events.Event, error) {
	var evs []events.Event
	for _, h := range env.Harnesses {
		sessions, err := h.Sessions()
		if err != nil {
			return nil, err
		}
		for _, s := range sessions {
			se, err := h.ReadSessionFile(s.Path, env.Settings.Host)
			if err != nil {
				return nil, err
			}
			for _, e := range se {
				if cutoff.IsZero() {
					evs = append(evs, e)
				} else if t, terr := time.Parse(time.RFC3339, e.Timestamp); terr == nil && !t.Before(cutoff) {
					evs = append(evs, e)
				}
			}
		}
	}
	return evs, nil
}

// takenList is every skill and command name that already exists.
func takenList(ctx context.Context, env *loop.Env) ([]string, error) {
	evs, err := ReadEvents(env, time.Time{})
	if err != nil {
		return nil, err
	}
	n, err := TakenNames(ctx, env, nil, evs)
	if err != nil {
		return nil, err
	}
	return n.Taken(), nil
}
