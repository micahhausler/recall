package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/evidence"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
)

const completionUsage = `Usage:
  recall completion zsh|bash|fish

Prints a completion script for the shell. Commands and flags complete, and
so do config keys, their known values, and recur job names, read from this
machine's config. The Homebrew cask installs the scripts; otherwise load one:

  zsh   recall completion zsh > "${fpath[1]}/_recall"
  bash  source <(recall completion bash)
  fish  recall completion fish > ~/.config/fish/completions/recall.fish
`

func newCompletionCmd() *cobra.Command {
	return &cobra.Command{
		Use:       "completion zsh|bash|fish",
		Long:      completionUsage,
		ValidArgs: []string{"zsh", "bash", "fish"},
		Args: func(c *cobra.Command, args []string) error {
			if len(args) != 1 || !slices.Contains(c.ValidArgs, args[0]) {
				return usageError{c, ""}
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			root, out := c.Root(), c.OutOrStdout()
			switch args[0] {
			case "zsh":
				return root.GenZshCompletion(out)
			case "bash":
				return root.GenBashCompletionV2(out, true)
			default:
				return root.GenFishCompletion(out, true)
			}
		},
	}
}

// Keys whose values complete from a fixed list, or as paths.
var (
	boolKeys = []string{"archive-chats.redact", "harness.*.enabled", "recur.jobs.*.enabled", "learn.replay"}
	pathKeys = []string{
		"store.path", "harness.*.source", "learn.targets", "learn.repos", "learn.repo_notes",
		"learn.skills", "learn.bin", "learn.settings", "lint.ignore", "keep.targets", "keep.bin",
		"keep.public", "extensions.*",
	}
	effortKeys = []string{"learn.observe_effort", "learn.propose_effort", "learn.apply_effort"}
)

// listValues are the keys whose values are a registry's names.
func listValues() map[string]func() []string {
	return map[string]func() []string{
		"store.kind":       store.Kinds,
		"harness.*.format": func() []string { return config.Formats },
		"learn.runner":     func() []string { return config.KnownHarnesses },
		"learn.review":     review.Names,
		"learn.evidence":   evidence.Names,
	}
}

// valuePatterns is every key completeValues knows.
func valuePatterns() []string {
	out := slices.Concat(boolKeys, pathKeys, effortKeys)
	return append(out, slices.Collect(maps.Keys(listValues()))...)
}

// completeKeys is every key the schema allows, each * filled from the
// config's tables and the names recall knows.
func completeKeys(c *config.Config) []string {
	var keys []string
	for _, p := range config.Patterns() {
		before, after, wild := strings.Cut(p, ".*")
		if !wild {
			keys = append(keys, p)
			continue
		}
		names := tableNames(c, before)
		switch before {
		case "harness":
			names = append(names, config.KnownHarnesses...)
		case "recur.jobs":
			names = append(names, config.SyncJob)
		}
		for _, n := range names {
			keys = append(keys, before+"."+n+after)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// completeValues are the values key takes, and how the shell completes the
// rest.
func completeValues(c *config.Config, home, key string) ([]string, cobra.ShellCompDirective) {
	p, ok := patternOf(key)
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	switch {
	case slices.Contains(boolKeys, p):
		return []string{"true", "false"}, cobra.ShellCompDirectiveNoFileComp
	case slices.Contains(pathKeys, p):
		return nil, cobra.ShellCompDirectiveDefault
	case slices.Contains(effortKeys, p):
		return config.Efforts(runnerOf(c, home)), cobra.ShellCompDirectiveNoFileComp
	}
	if f, ok := listValues()[p]; ok {
		return f(), cobra.ShellCompDirectiveNoFileComp
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// completeJobs are the recur job names the config declares.
func completeJobs(c *config.Config) []string { return tableNames(c, "recur.jobs") }

// tableNames are the keys of the table at key, sorted.
func tableNames(c *config.Config, key string) []string {
	m, _ := c.Get(key)
	t, _ := m.(map[string]any)
	return slices.Sorted(maps.Keys(t))
}

// patternOf is the schema pattern key matches.
func patternOf(key string) (string, bool) {
	ks := strings.Split(key, ".")
	for _, p := range config.Patterns() {
		ps := strings.Split(p, ".")
		if len(ps) != len(ks) {
			continue
		}
		match := true
		for i := range ps {
			match = match && (ps[i] == "*" || ps[i] == ks[i])
		}
		if match {
			return p, true
		}
	}
	return "", false
}

// runnerOf is learn.runner with defaults applied.
func runnerOf(c *config.Config, home string) string {
	if s, err := c.Settings(home, ""); err == nil {
		return s.Learn.Runner
	}
	r, _ := c.Get("learn.runner")
	name, _ := r.(string)
	return name
}

// completeWith loads the config without warnings and hands it to f; any
// error completes nothing.
func completeWith(f func(c *config.Config, home string) ([]string, cobra.ShellCompDirective)) cobra.CompletionFunc {
	return func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		home = filepath.Clean(home)
		c, err := config.Load(config.DefaultBase(home))
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		out, dir := f(c, home)
		var kept []string
		for _, s := range out {
			if strings.HasPrefix(s, toComplete) {
				kept = append(kept, s)
			}
		}
		return kept, dir
	}
}

// completeConfigArgs completes a key, then for set its value.
func completeConfigArgs(withValue bool) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		switch {
		case len(args) == 0:
			return completeWith(func(c *config.Config, _ string) ([]string, cobra.ShellCompDirective) {
				return completeKeys(c), cobra.ShellCompDirectiveNoFileComp
			})(cmd, args, toComplete)
		case len(args) == 1 && withValue:
			return completeWith(func(c *config.Config, home string) ([]string, cobra.ShellCompDirective) {
				return completeValues(c, home, args[0])
			})(cmd, args, toComplete)
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
}

// completeRecurJob completes recur run's one job name.
func completeRecurJob(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeWith(func(c *config.Config, _ string) ([]string, cobra.ShellCompDirective) {
		return completeJobs(c), cobra.ShellCompDirectiveNoFileComp
	})(cmd, args, toComplete)
}
