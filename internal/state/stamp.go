package state

import (
	"os"
	"path/filepath"
	"time"
)

// Due reports whether a periodic step last ran at least every ago, by its
// stamp file's time. A step that never ran is due.
func Due(stamp string, every time.Duration, now time.Time) bool {
	st, err := os.Stat(stamp)
	return err != nil || now.Sub(st.ModTime()) >= every
}

// Touch marks a periodic step as run now.
func Touch(stamp string, now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(stamp), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(stamp, nil, 0o644); err != nil {
		return err
	}
	return os.Chtimes(stamp, now, now)
}
