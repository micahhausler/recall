// Package hook is what the harness's session-start hook needs from
// recall, which only reads a local file, plus the recursion guard.
// `recall hook session-end`, which an older plugin still calls, does
// nothing; the recall sync timer runs the loop.
package hook

import (
	"encoding/json"
	"io"
	"os"
)

// GuardEnv is set in the environment of every harness process recall
// starts. A recall hook that sees it does nothing: the session is one of
// recall's own model calls.
const GuardEnv = "RECALL_HOOK"

// Guard is GuardEnv as the environment entry every harness run recall
// starts carries; model runners and harness inventories append it.
const Guard = GuardEnv + "=1"

// Guarded reports whether this process was started, directly or not, by a
// harness run recall itself made.
func Guarded() bool { return os.Getenv(GuardEnv) != "" }

// Input is the JSON a harness hands a hook on stdin; only the fields
// recall reads.
type Input struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	CWD            string `json:"cwd"`
	Event          string `json:"hook_event_name"`
}

// ReadInput reads a hook's stdin. Input that isn't the expected JSON is an
// empty Input, since a hook must never fail a session over its own input.
func ReadInput(r io.Reader) Input {
	var in Input
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err == nil {
		_ = json.Unmarshal(data, &in)
	}
	return in
}
