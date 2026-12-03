package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/skills"
	"github.com/spf13/cobra"
)

const skillsUsage = `Usage:
  recall skills [--since 90d] [--skills-dir DIR]... [--json]
  recall skills --taken      every skill and command name already in use

Lists every skill it can find with how often sessions invoked it, by the
model or by slash command, and flags retirement candidates. The skill list
is the runner's own, as a session started in your home directory sees it
(plugin skills as plugin:skill), plus the skill directories of each other
enabled agent and any --skills-dir. A project skill counts as found when
the transcript recorded where it loaded from.
`

// dirList is the --skills-dir directories.
type dirList []string

// skillsOpts are recall skills' flags.
type skillsOpts struct {
	since       string
	json, taken bool
	dirs        []string
}

func newSkillsCmd() *cobra.Command {
	var o skillsOpts
	c := &cobra.Command{
		Use:  "skills",
		Long: skillsUsage,
		Args: cobra.ArbitraryArgs,
		RunE: func(*cobra.Command, []string) error { return exit(cmdSkills(o)) },
	}
	fs := c.Flags()
	fs.StringVar(&o.since, "since", "90d", "window to count invocations over")
	fs.BoolVar(&o.json, "json", false, "print JSON instead of a table")
	fs.BoolVar(&o.taken, "taken", false, "print every skill and slash command name already taken, one per line")
	fs.StringArrayVar(&o.dirs, "skills-dir", nil, "an extra directory of <name>/SKILL.md (repeatable)")
	return c
}

func cmdSkills(o skillsOpts) int {
	env, err := loadArchiveEnv()
	if err != nil {
		return fail(err)
	}
	cutoff, err := parseSince(o.since, env.clk.Now())
	if err != nil {
		return fail(err)
	}
	evs, err := loop.ReadEvents(env.loop(), cutoff)
	if err != nil {
		return fail(err)
	}
	n, err := loop.TakenNames(context.Background(), env.loop(), o.dirs, evs)
	if err != nil {
		return fail(err)
	}
	if o.taken {
		for _, name := range n.Taken() {
			fmt.Println(name)
		}
		return 0
	}
	found := n.Skills
	rows := skills.Report(found, n.Commands, evs)
	if o.json {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rows); err != nil {
			return fail(err)
		}
		return 0
	}
	fmt.Printf("skills found: %d; events window: since %s\n", len(found), cutoff.Format("2006-01-02"))
	skills.Print(os.Stdout, rows, cutoff)
	return 0
}
