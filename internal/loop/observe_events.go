package loop

import (
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/model"
)

// LedgerLocal: the store couldn't give the rule ledger; this machine's copy is used.
type LedgerLocal struct{ Err error }

// SessionSkipped: a session couldn't be read or sized.
type SessionSkipped struct {
	Name string
	Err  error
}

// ArchiveReading: an archived week is being read.
type ArchiveReading struct{ Key string }

// UndatedSkipped: sessions with no timestamps fell outside a bounded window.
type UndatedSkipped struct{ N int }

// SessionObserved: a session was observed. Total 0 means no progress count.
type SessionObserved struct {
	Done, Total  int
	Label        string
	Observations int
	Hits         int
	Usage        model.Usage
	Partial      *learn.Partial
}

// SessionJudged: a session's cached observations were judged against new rules.
type SessionJudged struct {
	Done, Total int
	Label       string
	Hits        int
	Usage       model.Usage
}

// SessionFailed: a session's observe call failed; Err names the session.
type SessionFailed struct{ Err error }

// SessionHeld: a session failed to map on Tries passes and is skipped
// until its content changes.
type SessionHeld struct {
	Label string
	Tries int
	Err   string
}

// FailuresUnread: the record of failing sessions didn't read, or with
// Write, didn't save; the pass went on without it.
type FailuresUnread struct {
	Err   error
	Write bool
}

// FailStreak: N sessions failed in a row and the pass stopped.
type FailStreak struct{ N int }

// NotesStored: native memory notes read and stored.
type NotesStored struct{ Read, Changed int }

// EvidenceFailed: an evidence source didn't answer, wholly or partly.
type EvidenceFailed struct {
	Source string
	Err    error
}

// EvidenceStored: an evidence source's items were stored.
type EvidenceStored struct {
	Source         string
	Items, Changed int
}

// ObserveTotals: the pass's counts and model usage.
type ObserveTotals struct{ Result ObserveResult }

// HostUnobserved: a host archives sessions but has no recent observations.
type HostUnobserved struct {
	Host, Harness string
	Days          int
}

// StoreDown: the store didn't answer; only this machine's copy was used.
type StoreDown struct{ Err error }

// ObjectsWaiting: observations wait to be uploaded.
type ObjectsWaiting struct{ N int }

// WouldObserve: a dry run would observe a session.
type WouldObserve struct {
	Label  string
	Events int
}

// WouldJudge: a dry run would judge a session against new rules.
type WouldJudge struct {
	Label  string
	Events int
}

// DryRunNotes: a dry run would read native memory notes.
type DryRunNotes struct{ N int }

// DryRunEvidence: a dry run would read evidence sources.
type DryRunEvidence struct{ Sources []string }

// DryRunTotals: a dry run's counts.
type DryRunTotals struct{ Observed, Judged, Cached int }

func (LedgerLocal) event()     {}
func (SessionSkipped) event()  {}
func (ArchiveReading) event()  {}
func (UndatedSkipped) event()  {}
func (SessionObserved) event() {}
func (SessionJudged) event()   {}
func (SessionFailed) event()   {}
func (FailStreak) event()      {}
func (SessionHeld) event()     {}
func (FailuresUnread) event()  {}
func (NotesStored) event()     {}
func (EvidenceFailed) event()  {}
func (EvidenceStored) event()  {}
func (ObserveTotals) event()   {}
func (HostUnobserved) event()  {}
func (StoreDown) event()       {}
func (ObjectsWaiting) event()  {}
func (WouldObserve) event()    {}
func (WouldJudge) event()      {}
func (DryRunNotes) event()     {}
func (DryRunEvidence) event()  {}
func (DryRunTotals) event()    {}
