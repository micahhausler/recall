// Command recall keeps an agent's memory honest: it archives coding-agent
// transcripts, reports on skill use, lints context files, and manages the
// recurring jobs that do so.
package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/version"
	"github.com/micahhausler/recall/internal/wrap"
)

// command is one top-level command. A visible one is for people and is in
// `recall --help`; a hidden one is called by the timer, a skill, a hook, or
// a script, is in `recall --help --all` only, and stays callable.
type command struct {
	name    string
	visible bool
	lines   [][2]string
	new     func() *cobra.Command
}

var commands = []command{
	{"init", true, [][2]string{
		{"init [--dry-run]", "set this machine up: a few questions, one summary, one confirmation"},
		{"init --reconfigure", "ask every question again"},
		{"init --claim", "make this machine the proposing machine"},
		{"init --join s3://BUCKET", "join the store another machine set up"},
	}, newInitCmd},
	{"sync", true, [][2]string{{"sync [--force]", "run each step that's due: imports, archive, observe, propose on the proposing machine"}}, newSyncCmd},
	{"report", true, [][2]string{{"report [--since 30d|all]", "say what recall noticed; no model call"}}, newReportCmd},
	{"status", true, [][2]string{{"status", "what is on, the timer and its last run, the proposing machine, pending proposals"}}, newStatusCmd},
	{"proposals", true, [][2]string{{"proposals", "list sent proposals and what became of them"}}, newProposalsCmd},
	{"config", true, [][2]string{{"config show|get|set|doctor", "read, write, and repair the layered TOML config"}}, newConfigCmd},
	{"recur", true, [][2]string{{"recur sync|check|list|run", "install, check, list, or run the recurring jobs the config declares, in cron or launchd"}}, newRecurCmd},

	{"observe", false, [][2]string{{"observe [--since 30d|all]", "observe new or changed sessions, one model call each"}}, newObserveCmd},
	{"archive", false, [][2]string{
		{"archive [--lookback N]", "upload each finished week missing from the store"},
		{"archive build WEEK OUT", "write one week's tarball locally"},
	}, newArchiveCmd},
	{"propose", false, [][2]string{{"propose [--out DIR]", "fold observations into proposals and send them for review"}}, newProposeCmd},
	{"import", false, [][2]string{{"import [NAME...]", "fetch sessions through the import plugins config names"}}, newImportCmd},
	{"lint", false, [][2]string{{"lint [FILES...]", "find stale paths and commands in context files"}}, newLintCmd},
	{"skills", false, [][2]string{{"skills", "report which skills sessions actually invoke"}}, newSkillsCmd},
	{"events", false, [][2]string{{"events [PATH...]", "print normalized transcript events as JSONL"}}, newEventsCmd},
	{"hook", false, [][2]string{{"hook ...", "what the plugin's session-start hook runs"}}, newHookCmd},
	{"extension", false, [][2]string{{"extension NAME", "print the owner's extension files for a skill"}}, newExtensionCmd},
	{"learn", false, [][2]string{{"learn ...", "the learning loop's steps under their earlier names"}}, newLearnCmd},
	{"archive-chats", false, [][2]string{{"archive-chats ...", "the archive verbs under their earlier names"}}, newArchiveChatsCmd},
	{"completion", false, [][2]string{{"completion zsh|bash|fish", "print a shell completion script"}}, newCompletionCmd},
}

// helpRows are the lines help lists for the named top-level command.
func helpRows(name string) ([][2]string, bool) {
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == name })
	if i < 0 {
		return nil, false
	}
	return commands[i].lines, true
}

// usage is the help text; all adds the hidden commands.
func usage(root *cobra.Command, all bool) string {
	var b strings.Builder
	b.WriteString("recall keeps an agent's memory honest.\n\nUsage:\n")
	list := func(visible bool) {
		for _, c := range root.Commands() {
			lines, ok := helpRows(c.Name())
			if ok && c.Hidden != visible {
				for _, l := range lines {
					fmt.Fprintf(&b, "  recall %-28s %s\n", l[0], l[1])
				}
			}
		}
	}
	list(true)
	if all {
		b.WriteString("\nCalled by the timer, skills, hooks, and scripts (docs/commands.md):\n")
		list(false)
	}
	b.WriteString("\nRun 'recall <command> -h' for a command's flags, and 'recall --version' for the release tag.\n")
	if !all {
		b.WriteString("Run 'recall --help --all' to also list the commands the timer, skills, hooks, and scripts call.\n")
	}
	return b.String()
}

// newRoot is a fresh command tree, so no flag state outlives one run.
func newRoot() *cobra.Command {
	cobra.EnableCommandSorting = false
	root := &cobra.Command{
		Use:               "recall",
		Version:           version.Version,
		Args:              cobra.ArbitraryArgs,
		SilenceUsage:      true,
		SilenceErrors:     true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		RunE: func(c *cobra.Command, args []string) error {
			if all, _ := c.Flags().GetBool("all"); all && len(args) == 0 {
				args = []string{"--all"}
			}
			if len(args) > 0 {
				return unknownCommand(args[0])
			}
			fmt.Fprint(c.ErrOrStderr(), wrap.Help(usage(c, false), stderrWidth()))
			return exitCode(2)
		},
	}
	root.SetVersionTemplate("recall {{.Version}}\n")
	root.Flags().Bool("version", false, "print the release tag")
	root.Flags().Bool("all", false, "with --help: also list the commands the timer, skills, hooks, and scripts call")
	root.SetHelpFunc(func(c *cobra.Command, _ []string) { fmt.Fprint(c.OutOrStdout(), wrap.Help(helpText(c), stdoutWidth())) })
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error { return usageError{c, err.Error()} })
	help := &cobra.Command{
		Use:  "help [COMMAND]",
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			all, _ := c.Flags().GetBool("all")
			target, _, err := c.Root().Find(args)
			if err != nil || !target.HasParent() {
				fmt.Fprint(c.OutOrStdout(), wrap.Help(usage(c.Root(), all), stdoutWidth()))
				return nil
			}
			fmt.Fprint(c.OutOrStdout(), wrap.Help(helpText(target), stdoutWidth()))
			return nil
		},
	}
	help.Flags().Bool("all", false, "also list the commands the timer, skills, hooks, and scripts call")
	root.SetHelpCommand(help)
	for _, c := range commands {
		cmd := c.new()
		cmd.Hidden = !c.visible
		root.AddCommand(cmd)
	}
	return root
}

// helpText is c's usage: its own, or its nearest ancestor's.
func helpText(c *cobra.Command) string {
	for ; c.HasParent(); c = c.Parent() {
		if c.Long != "" {
			return c.Long
		}
	}
	all, _ := c.Flags().GetBool("all")
	return usage(c, all)
}

// exitCode is a nonzero exit status carried out of a command.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// exit is RunE's error for a step's exit status.
func exit(code int) error {
	if code == 0 {
		return nil
	}
	return exitCode(code)
}

// usageError prints msg, when set, and cmd's usage on stderr; exit 2.
type usageError struct {
	cmd *cobra.Command
	msg string
}

func (e usageError) Error() string { return e.msg }

// unknownCommandError is a word recall has no command for.
type unknownCommandError string

func (e unknownCommandError) Error() string { return fmt.Sprintf("unknown command %q", string(e)) }

func unknownCommand(word string) error { return unknownCommandError(word) }

// noArgs rejects any positional argument.
func noArgs(c *cobra.Command, args []string) error {
	if len(args) > 0 {
		name := strings.TrimPrefix(c.CommandPath(), "recall ")
		return usageError{c, fmt.Sprintf("%s takes no argument %q", name, args[0])}
	}
	return nil
}

// exactly prints the usage unless there are n arguments.
func exactly(n int) cobra.PositionalArgs {
	return func(c *cobra.Command, args []string) error {
		if len(args) != n {
			return usageError{c, ""}
		}
		return nil
	}
}

// usageOnly is RunE for a command word that needs a subcommand.
func usageOnly(c *cobra.Command, _ []string) error { return usageError{c, ""} }

func main() {
	review.UseSystemRemotes()
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	root := newRoot()
	root.SetArgs(args)
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		if !c.HasParent() {
			return unknownCommand(firstUnknown(args))
		}
		return usageError{c, err.Error()}
	})
	err := root.Execute()
	var code exitCode
	var ue usageError
	var unknown unknownCommandError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &ue):
		if ue.msg != "" {
			fmt.Fprintf(os.Stderr, "recall: %s\n", ue.msg)
		}
		fmt.Fprint(os.Stderr, wrap.Help(helpText(ue.cmd), stderrWidth()))
	case errors.As(err, &unknown):
		fmt.Fprintf(os.Stderr, "recall: %s\n\n%s", unknown, wrap.Help(usage(root, false), stderrWidth()))
	default:
		fmt.Fprintf(os.Stderr, "recall: %v\n", err)
	}
	return 2
}

// firstUnknown is the first argument that isn't one of the root's flags.
func firstUnknown(args []string) string {
	for _, a := range args {
		if !slices.Contains([]string{"-h", "--help", "--all", "--version"}, a) {
			return a
		}
	}
	return args[0]
}

func fail(err error) int {
	fmt.Fprintf(os.Stderr, "recall: %s\n", scrubOut(errText(err)))
	return 2
}

// failHome, set while init runs, makes scrubOut keep the home directory
// out of what it prints.
var failHome string

// scrubOut is msg as init may print it.
func scrubOut(msg string) string {
	if failHome == "" {
		return msg
	}
	return scrubStatus(msg, failHome)
}

// shortHost is `hostname -s`: the name before the first dot.
func shortHost(h string) string {
	if i := indexByte(h, '.'); i >= 0 {
		return h[:i]
	}
	return h
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}
