package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/hook"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/spf13/cobra"
)

const hookUsage = `Usage:
  recall hook session-start    print the repo note for the repo a session starts in

The recall plugin installs this as Claude Code's and Codex's SessionStart
hook. It reads only local files: with learn.repo_notes set, it adds the
owner's repo note for the repo the session starts in to the session's
context, and prints nothing otherwise.

session-end, which an older plugin's SessionEnd hook runs, and work, which
session-end used to start in the background, do nothing; the recall sync timer
runs the loop.
`

func hookStateDir(env *archiveEnv) string {
	return config.StateDir(env.home)
}

// hookStdin is the hook's input; tests swap it.
var hookStdin = func() io.Reader { return os.Stdin }

func newHookCmd() *cobra.Command {
	return &cobra.Command{
		Use:       "hook session-start",
		Long:      hookUsage,
		ValidArgs: []string{"session-start", "session-end", "work"},
		Args: func(c *cobra.Command, args []string) error {
			if len(args) != 1 || !slices.Contains(c.ValidArgs, args[0]) {
				return usageError{c, ""}
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error { return exit(cmdHook(args[0])) },
	}
}

func cmdHook(event string) int {
	if event != "session-start" {
		// An older plugin's SessionEnd hook; read its input so the harness's
		// write doesn't fail.
		io.Copy(io.Discard, io.LimitReader(hookStdin(), 1<<20))
		return 0
	}
	// A hook must never fail or slow a session: every path below answers
	// 0, and says what went wrong only on stderr.
	if hook.Guarded() {
		return 0 // one of recall's own model calls; leave it alone
	}
	env, err := loadArchiveEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: %v\n", err)
		return 0
	}
	if err := sessionStart(hook.ReadInput(hookStdin()), env, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "recall: %v\n", err)
	}
	return 0
}

// sessionStart writes the SessionStart hook's answer: the repo note for the
// repo holding the session's directory as added context, or nothing.
func sessionStart(in hook.Input, env *archiveEnv, w io.Writer) error {
	text, err := learn.RepoNoteContext(loop.RepoNotesDir(env.settings), in.CWD, env.home, loop.GitDirs(env.settings))
	if err != nil || text == "" {
		return err
	}
	out := map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "SessionStart",
		"additionalContext": text,
	}}
	return json.NewEncoder(w).Encode(out)
}
