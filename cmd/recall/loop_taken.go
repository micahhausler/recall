package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/skills"
)

// names is what's taken on this machine: the skills the runner's harness
// reports for a session started in home, the skill directories of each
// other enabled harness, any extra skill directories, and every slash
// command the runner's harness accepts. Commands are its startup list plus
// the built-ins sessions actually ran, since a headless session doesn't
// list interactive-only commands like /resume.
type names struct {
	skills   []skills.Skill
	commands map[string]bool
}

func (n names) taken() []string {
	set := map[string]bool{}
	for _, s := range n.skills {
		set[s.Name] = true
	}
	for c := range n.commands {
		set[c] = true
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func takenNames(ctx context.Context, env *archiveEnv, extra []string, evs []events.Event) (names, error) {
	n := names{commands: map[string]bool{}}
	found, err := skills.Discover(extra)
	if err != nil {
		return n, err
	}
	n.skills = found
	for _, h := range env.harnesses {
		if h.Name() != env.settings.Learn.Runner {
			// Only the runner's CLI runs; another agent's skills come from disk.
			if dirs := config.SkillDirs(h.Name(), env.home); len(dirs) > 0 {
				if found, err := skills.Discover(dirs); err == nil {
					n.skills = append(n.skills, found...)
				}
			}
			continue
		}
		inv, err := h.Inventory(ctx, env.home)
		if err != nil {
			return n, fmt.Errorf("%s inventory: %w", h.Name(), err)
		}
		for _, name := range inv.Skills {
			n.skills = append(n.skills, skills.Skill{Name: name})
		}
		for _, c := range inv.Commands {
			n.commands[c] = true
		}
	}
	for _, e := range evs {
		if e.Kind == events.BuiltinCommand && e.Skill != "" {
			n.commands[e.Skill] = true
		}
	}
	return n, nil
}

// readEvents reads every enabled harness's sessions on this machine, keeping
// events at or after cutoff (all of them for a zero cutoff).
func readEvents(env *archiveEnv, cutoff time.Time) ([]events.Event, error) {
	var evs []events.Event
	for _, h := range env.harnesses {
		sessions, err := h.Sessions()
		if err != nil {
			return nil, err
		}
		for _, s := range sessions {
			se, err := h.ReadSessionFile(s.Path, env.settings.Host)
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
func takenList(ctx context.Context, env *archiveEnv) ([]string, error) {
	evs, err := readEvents(env, time.Time{})
	if err != nil {
		return nil, err
	}
	n, err := takenNames(ctx, env, nil, evs)
	if err != nil {
		return nil, err
	}
	return n.taken(), nil
}
