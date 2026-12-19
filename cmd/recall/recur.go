package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/spf13/cobra"
)

const recurUsage = `Usage:
  recall recur sync         reconcile declared jobs with cron or launchd
  recall recur check        change nothing; list each job as installed and what
                            a sync would change; exit 1 on drift
  recall recur list         show the declared jobs and which file each comes from
  recall recur run NAME     run one job now with recur.env and its log, on top
                            of this shell's environment
  --quiet                   with sync: print only changes, never fail
`

func newRecurCmd() *cobra.Command {
	var quiet bool
	c := &cobra.Command{
		Use:  "recur",
		Long: recurUsage,
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError{c, ""}
			}
			return exit(cmdRecur("sync", nil, quiet))
		},
	}
	c.PersistentFlags().BoolVar(&quiet, "quiet", false, "with sync: print only changes, never fail")
	for _, verb := range []string{"sync", "check", "list", "run NAME"} {
		sub := &cobra.Command{
			Use:  verb,
			Args: cobra.ArbitraryArgs,
			RunE: func(c *cobra.Command, args []string) error {
				return exit(cmdRecur(c.Name(), append([]string{c.Name()}, args...), quiet))
			},
		}
		if sub.Name() == "run" {
			sub.ValidArgsFunction = completeRecurJob
		}
		c.AddCommand(sub)
	}
	return c
}

// recurExec is recurMain; tests swap it so no test reaches a scheduler.
var recurExec = recurMain

func cmdRecur(cmd string, rest []string, quiet bool) int {
	rc, err := recurExec(cmd, rest, quiet, recur.ForOS(), "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: %v\n", err)
		if quiet {
			return 0
		}
		return 2
	}
	return rc
}

func recurMain(cmd string, rest []string, quiet bool, scheduler, self string) (int, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return 2, err
	}
	c, err := loadConfig(config.DefaultBase(home))
	if err != nil {
		return 2, err
	}
	hostname, _ := os.Hostname()
	var settings *config.Settings
	if host := shortHost(hostname); cmd == "run" && len(rest) == 2 {
		// the job's command reads the other keys, with recur.env set
		settings, err = c.RunSettings(home, host, rest[1])
	} else {
		settings, err = c.Settings(home, host)
	}
	if err != nil {
		return 2, err
	}
	if self == "" {
		self, err = selfPath()
		if err != nil {
			return 2, err
		}
	}
	load := recur.LoadSetup
	if cmd == "run" {
		load = recur.RunSetup
	}
	setup, err := load(settings, self, os.Getenv(config.EnvVar), home)
	if err != nil {
		return 2, err
	}
	jobs := settings.Recur.Jobs

	switch cmd {
	case "run":
		if len(rest) != 2 {
			return 2, fmt.Errorf("run needs a job name")
		}
		var echo io.Writer
		if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			echo = os.Stdout
		}
		rc, err := setup.Run(rest[1], jobs, echo)
		if err != nil {
			return rc, err
		}
		return rc, nil
	case "list":
		fmt.Printf("config: %s%s\n", tilde(c.Base, home), missingNote(c.Base))
		fmt.Printf("prefix: %s\n", setup.Prefix)
		if setup.CronTZ != "" {
			fmt.Printf("crontz: %s\n", setup.CronTZ)
		}
		for _, e := range settings.Recur.Env {
			fmt.Printf("env:    %s\n", e)
		}
		for _, name := range sortedNames(jobs) {
			j := jobs[name]
			fmt.Printf("%-20s %-16s %s  (%s)\n", j.Name, j.Schedule, j.Command, tilde(j.Source.File, home))
		}
		return 0, nil
	case "sync", "check":
		check := cmd == "check"
		if scheduler == "cron" {
			if w := recur.CronTZIgnored(setup.CronTZ, cronRoot, time.Now()); w != "" {
				fmt.Fprintf(os.Stderr, "recall: warning: %s\n", w)
			}
		}
		sched, err := recur.New(scheduler, setup)
		if err != nil {
			return 2, err
		}
		plan, err := sched.Sync(jobs, check, os.Stdout)
		if err != nil {
			return 2, err
		}
		if check {
			if len(jobs) == 0 && len(plan) == 0 {
				fmt.Println("recall recur: no jobs declared")
			} else if len(plan) == 0 {
				fmt.Println("recall recur: up to date")
			}
			if len(plan) > 0 {
				return 1, nil
			}
			return 0, nil
		}
		if len(plan) == 0 && !quiet {
			fmt.Println("recall recur: up to date")
		}
		return 0, nil
	default:
		fmt.Fprint(os.Stderr, recurUsage)
		return 2, nil
	}
}

// cronRoot is where recur and doctor look for the installed cron; tests
// clear it.
var cronRoot = "/"

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func missingNote(path string) string {
	if _, err := os.Stat(path); err != nil {
		return " (missing)"
	}
	return ""
}
