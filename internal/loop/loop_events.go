package loop

import (
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/model"
)

// NotProposer: another machine proposes for the store, so this one didn't
// write the store ledger. ReviewsKey is where this run's reviews went, ""
// when it recorded none; ReviewsErr is why writing them failed.
type NotProposer struct {
	Claim, Host string
	ReviewsKey  string
	ReviewsErr  error
}

// ObservedUndated: sessions observed before observations carried the session's time.
type ObservedUndated struct{ N int }

// RulesSynced: the targets' rules were put on the ledger at Path.
type RulesSynced struct {
	Path                            string
	Rules                           int
	Added, Removed, Reworded, Moved int
}

// ClaimUnreadable: the proposing-machine claim couldn't be read; the reduce goes on.
type ClaimUnreadable struct{ Err error }

// Reduced: the reduce wrote its proposals.
type Reduced struct {
	Proposals string
	Usage     model.Usage
}

// AlreadyApplied: an earlier apply finished the run in Dir.
type AlreadyApplied struct{ Dir string }

// Planned: what the apply plan applies and skips, and why.
type Planned struct{ Plan *learn.Plan }

// WouldStage: a dry run would stage a repo's changes.
type WouldStage struct{ Repo, Branch, Worktree string }

// NothingToApply: the plan holds no proposal ready to apply.
type NothingToApply struct{}

// LedgerSaveFailed: the ledger with the apply's reviews couldn't be saved.
type LedgerSaveFailed struct{ Err error }

// Applied: the apply's outcomes and changes; Held are the routes Planned reported as skipped.
type Applied struct {
	Plan   *learn.Plan
	Result *learn.ApplyResult
	Held   map[string]bool
}

// Unplaced: Proposals were held back because no git checkout holds
// NoCheckout or git doesn't track Untracked; the rest of the run applied.
type Unplaced struct {
	Proposals             int
	NoCheckout, Untracked []string
}

// ReviewCheckFailed: a publisher couldn't say what became of its reviews.
type ReviewCheckFailed struct{ Err error }

// ReviewsDecided: N reviews were decided since the last check.
type ReviewsDecided struct{ N int }

// NoProposals: the run's reduce proposed nothing.
type NoProposals struct{}

// ReviewsNotRefreshed: a sync holds Lock, so the reviews are this machine's copy.
type ReviewsNotRefreshed struct{ Lock string }

func (NotProposer) event()         {}
func (ObservedUndated) event()     {}
func (RulesSynced) event()         {}
func (ClaimUnreadable) event()     {}
func (Reduced) event()             {}
func (AlreadyApplied) event()      {}
func (Planned) event()             {}
func (WouldStage) event()          {}
func (NothingToApply) event()      {}
func (LedgerSaveFailed) event()    {}
func (Applied) event()             {}
func (Unplaced) event()            {}
func (ReviewCheckFailed) event()   {}
func (ReviewsDecided) event()      {}
func (NoProposals) event()         {}
func (ReviewsNotRefreshed) event() {}
