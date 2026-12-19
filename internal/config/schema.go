package config

import (
	"path/filepath"
	"time"
)

// Settings is the typed view of the merged config, defaults applied.
type Settings struct {
	Host      string
	Store     StoreSettings
	Archive   ArchiveSettings
	Harnesses map[string]HarnessSettings
	Recur     RecurSettings
	Learn     LearnSettings
	Lint      LintSettings
	Keep      KeepSettings
	Review    ReviewSettings
	// Extensions are the owner's instruction files per extension point (a
	// skill name, or learn-reduce), home-expanded, in order.
	Extensions map[string][]string
}

// ReviewSettings say how recall reaches the repositories it sends changes
// to for review.
type ReviewSettings struct {
	// Assignees are the logins assigned to each pull request the pr
	// publisher opens. Empty assigns no one.
	Assignees   []string
	Credentials CredentialSettings
	// Repos are the checkouts named by hand, so one can say where its git
	// directory is.
	Repos map[string]ReviewRepo
}

// ReviewRepo is one checkout. GitDir overrides where its git directory is;
// empty is .git in the work tree.
type ReviewRepo struct {
	Path   string
	GitDir string
}

// Separate reports whether the git directory is somewhere other than .git
// in the work tree, where git alone won't find it.
func (r ReviewRepo) Separate() bool {
	return r.GitDir != "" && filepath.Clean(r.GitDir) != filepath.Join(r.Path, ".git")
}

// CredentialSettings name a command that supplies a credential per
// repository (docs/pr-credentials.md), for the pr publisher and the github
// evidence source to act as in place of whatever gh is signed in as. With
// no command, both use the machine's own gh login and git identity.
type CredentialSettings struct {
	// Command is the program and its arguments, run without a shell.
	Command []string
	// Timeout bounds one run of the command.
	Timeout time.Duration
}

// LintSettings configure the staleness lint.
type LintSettings struct {
	// Ignore lists paths lint never reports, such as a side file that
	// sparse checkout deliberately keeps off this machine.
	Ignore []string
}

// KeepSettings are the keep skill's keys the binary reads too.
type KeepSettings struct {
	// Public lists paths shared publicly, where nothing personal goes; the
	// apply step marks a worktree under one as public.
	Public []string
	// Targets and Bin are the keep skill's, read through config get; the
	// binary only reports their defaults.
	Targets []string
	Bin     string
}

// DefaultJobEnabled is a recur job's enabled when the job doesn't set it.
const DefaultJobEnabled = true

// LearnSettings configure the learning loop (docs/learning.md).
type LearnSettings struct {
	// Runner is the harness CLI model calls go through.
	Runner string
	// ObserveModel reads one session; ProposeModel folds a window into proposals.
	ObserveModel string
	ProposeModel string
	// ObserveEffort, ProposeEffort, and ApplyEffort are the effort level each
	// step's model runs at, one of the runner's Efforts; empty passes
	// none, and the harness default applies. Replays run at ObserveEffort.
	ObserveEffort string
	ProposeEffort string
	ApplyEffort   string
	// Targets are the context files rules live in.
	Targets []string
	// Repos are the checkouts whose own context files a repo-only lesson
	// may land in.
	Repos []string
	// RepoNotes is a directory inside a private git checkout that holds a
	// file of rules for each repo recall doesn't change; empty is off.
	RepoNotes string
	// RetireDays: a rule with no relevance for this long is proposed for
	// retirement; 0 in the file reads as DefaultRetireDays.
	RetireDays int
	// Budget is how many tokens one target file may cost, estimated at
	// four characters a token; 0 is no budget.
	Budget int
	// ObserveWorkers is how many sessions the observe step reads at once,
	// MinObserveWorkers to MaxObserveWorkers.
	ObserveWorkers int
	// ApplyModel edits worktrees with the reviewed proposals.
	ApplyModel string
	// Skills is where a new skill lands, as <Skills>/<name>/SKILL.md; Bin is
	// where a graduated script lands.
	Skills string
	Bin    string
	// Settings is the harness settings file a graduated hook or permission
	// rule goes in; empty turns those two off.
	Settings string
	// Review is the publisher an applied change goes to: pr or branch.
	Review string
	// Check is a shell command run in each changed worktree with the staged
	// diff on stdin; a nonzero exit holds that repo's change back.
	Check string
	// RepeatEvidenceSessions, when above 0, lets a new rule rest on repeat
	// evidence alone when the binary counted the repeat in at least that
	// many sessions; 0 turns that off.
	RepeatEvidenceSessions int
	// Replay asks, in one tool-less model call that executes nothing, what
	// the agent would do next at the moment that earned a proposed rule,
	// with and without the rule, and holds back an add the replay shows
	// changing nothing. It also replays, without them, rules
	// earned only on models no recent session ran, and proposes retiring
	// one the current model follows unprompted in every replay. Each replay
	// is a model call, so it is off by default.
	Replay bool
	// Evidence names the sources outside the chat the map reads, such as
	// "github": review comments and failed checks on agent-authored pull
	// requests in the learn.repos origins. Empty, the default, reads none.
	Evidence []string
	// EvidenceTrailer is the commit trailer that marks an agent-authored
	// pull request to an evidence source. Set it when your harness writes
	// a different trailer, or attribution is off and you add your own.
	EvidenceTrailer string
}

type StoreSettings struct {
	Kind string
	Path string // fs only
	S3   S3Settings
}

type S3Settings struct {
	Profile  string
	Region   string
	Bucket   string
	Endpoint string
}

type ArchiveSettings struct {
	// Redact replaces secret-shaped tokens in weekly archives, stored
	// observations, and the session and observation text model calls read.
	Redact bool
}

type HarnessSettings struct {
	Source  string
	Enabled bool
	// Format is the known harness whose transcript format a harness
	// recall doesn't know shares, or FormatEvents; empty for a known one.
	Format string
	// Import is the plugin that fetches an events harness's sessions
	// (docs/import.md); nil when none is configured.
	Import *ImportSettings
}

// ImportSettings name the plugin an events harness imports through.
type ImportSettings struct {
	// Command is the program and its arguments, run without a shell.
	Command []string
	// Timeout bounds one run of the plugin.
	Timeout time.Duration
}

// DefaultImportTimeout bounds one import run when import.timeout is unset.
const DefaultImportTimeout = 10 * time.Minute

type RecurSettings struct {
	Env    []string
	CronTZ string
	Jobs   map[string]Job
	// Off holds the jobs a file declares with enabled = false.
	Off map[string]Job
}

type Job struct {
	Name     string
	Schedule string
	Command  string
	Source   Origin // where the command was set
}
