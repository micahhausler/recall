package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/micahhausler/recall/internal/atomicfile"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
)

// MaxSessionTries is how many passes may fail to map one session before
// observe skips it until its content changes. A pass counts toward it
// only when another session's model call succeeded in that pass, so an
// outage counts for none.
const MaxSessionTries = 3

// SessionFailure is one session observe failed to map, by its label.
type SessionFailure struct {
	// Content marks the session's events when it last failed; a change
	// starts the count over.
	Content string `json:"content"`
	Tries   int    `json:"tries"`
	Err     string `json:"err"`
	At      string `json:"at"`
}

// Held reports a session observe skips until its content changes.
func (f SessionFailure) Held() bool { return f.Tries >= MaxSessionTries }

// Failures is each failing session on this machine, by its label.
type Failures map[string]SessionFailure

// LoadFailures reads this machine's failing sessions; a missing file is
// none.
func LoadFailures(home string) (Failures, error) {
	data, err := os.ReadFile(config.ObserveFailuresPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return Failures{}, nil
	}
	if err != nil {
		return nil, err
	}
	f := Failures{}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", config.ObserveFailuresPath(home), err)
	}
	return f, nil
}

// Save writes the failing sessions, or removes the file when none are left.
func (f Failures) Save(home string) error {
	path := config.ObserveFailuresPath(home)
	if len(f) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

// contentMark is what a failure remembers of a session's events.
func contentMark(evs []events.Event) string {
	last := ""
	for _, e := range evs {
		last = max(last, e.Timestamp)
	}
	return strconv.Itoa(len(evs)) + "@" + last
}
