package config

import (
	"path/filepath"
	"regexp"
)

// RecurPrefix marks recall's crontab block and prefixes its LaunchAgent labels.
const RecurPrefix = "recall.recur"

// SchedulerName limits recur job names and the prefix: launchd needs a
// label and logs a filename.
var SchedulerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// StateDir is recall's state directory under home.
func StateDir(home string) string {
	return filepath.Join(home, ".local", "state", "recall")
}

// LedgerPath is the rule ledger under home.
func LedgerPath(home string) string {
	return filepath.Join(StateDir(home), "ledger.json")
}

// CandidatesPath is the candidate ledger under home.
func CandidatesPath(home string) string {
	return filepath.Join(StateDir(home), "learn", "candidates.json")
}

// PendingDir is where observe writes analysis/ keys before `recall sync`
// uploads them.
func PendingDir(home string) string {
	return filepath.Join(StateDir(home), "pending")
}

// UploadedDir holds a marker per PendingDir key already uploaded.
func UploadedDir(home string) string {
	return filepath.Join(StateDir(home), "uploaded")
}

// SyncStatePath is each step's result from the last `recall sync`.
func SyncStatePath(home string) string {
	return filepath.Join(StateDir(home), "sync.json")
}

// ObserveFailuresPath is the sessions observe failed to map on this machine.
func ObserveFailuresPath(home string) string {
	return filepath.Join(StateDir(home), "observe-failures.json")
}
