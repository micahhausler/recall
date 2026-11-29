package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/micahhausler/recall/internal/hook"
	"github.com/micahhausler/recall/internal/learn"
)

const hookUsage = `Usage:
  recall hook session-start    print the repo note for the repo a session starts in

The recall plugin installs this as Claude Code's SessionStart hook. It reads
only local files: with learn.repo_notes set, it adds the owner's repo note for
the repo the session starts in to the session's context, and prints nothing
otherwise.

session-end, which an older plugin's SessionEnd hook runs, and work, which
session-end used to start in the background, do nothing; the recall sync timer
runs the loop.
`

func hookStateDir(env *archiveEnv) string {
	return filepath.Join(env.home, ".local", "state", "recall")
}

// hookStdin is the hook's input; tests swap it.
var hookStdin = func() io.Reader { return os.Stdin }

func cmdHook(args []string) int {
	if len(args) != 1 {
		fmt.Fprint(os.Stderr, hookUsage)
		return 2
	}
	switch args[0] {
	case "session-end", "work":
		// An older plugin's SessionEnd hook; read its input so the harness's
		// write doesn't fail.
		io.Copy(io.Discard, io.LimitReader(hookStdin(), 1<<20))
		return 0
	case "session-start":
	default:
		fmt.Fprint(os.Stderr, hookUsage)
		return 2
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
	text, err := learn.RepoNoteContext(repoNotesDir(env), in.CWD, env.home)
	if err != nil || text == "" {
		return err
	}
	out := map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "SessionStart",
		"additionalContext": text,
	}}
	return json.NewEncoder(w).Encode(out)
}
