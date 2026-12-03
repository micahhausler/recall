package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/micahhausler/recall"
	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/kiro"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/wrap"
)

// initSummary is what init will do, gathered before it writes anything.
type initSummary struct {
	home string
	// s is the settings once the plan is written.
	s     *config.Settings
	plan  []config.KV
	notes []string
	// setFile is the drop-in the plan goes to, and whether it exists yet.
	setFile       string
	setFileExists bool
	// storeNew: the fs store's directory doesn't exist yet.
	storeNew bool
	// claim is the store's proposing machine before init; "" when none.
	claim string
	// newClaim: init records this machine as the store's proposing machine.
	newClaim bool
	// proposes: this machine is the store's proposing machine once init is done.
	proposes bool
	// storeLater: the store, its claim and cached observations among it,
	// is read only after the confirmation.
	storeLater bool
	// window is the backfill's window, "" for none; proposeNow sends
	// proposals right after it.
	window     string
	proposeNow bool
	// sched is what syncing the scheduler would change, per job;
	// schedErr says why it couldn't be read.
	sched    []schedChange
	schedErr error
	// schedStale: the scheduler doesn't match the declared jobs.
	schedStale bool
	scheduler  string
	// runnerSet: a config file sets learn.runner.
	runnerSet bool
	// cliGap is the directory the runner's CLI is in that the timer's
	// PATH leaves out; "" for none.
	cli, cliGap string
	// cliDefault is the scheduler's default PATH when recur.env sets none.
	cliDefault string
	contexts   []initContext
	// sessions is the backfill window's estimate, and pace the last
	// mapWindowDays', for the weekly cost.
	sessions, pace sessionEstimate
	// kiroSkills names the skills init installs into Kiro; "" for none.
	kiroSkills string
	// contextChars is the context file the runner's CLI loads into each call.
	contextChars int
	stateExists  bool
	ledgerExists bool
	// awsCalls are the AWS calls after the confirmation, in order; s3Weekly
	// is this machine's compressed archive bytes a week.
	awsCalls []string
	s3Weekly float64
	// s3: init sets up or joins a bucket; join: it joins one; mayCreate:
	// it names the bucket itself and may create it.
	s3, join, mayCreate bool
}

// initContext is one context file and the checkout it is in; root is ""
// outside one.
type initContext struct{ path, root string }

// sessionEstimate counts the last mapWindowDays: sessions with an owner
// prompt, those not yet observed, and observed ones to judge against rules.
type sessionEstimate struct {
	owned, observe, judge int
	// chars is what the calls now send; ownedChars what observing every
	// owned session fresh would.
	chars, ownedChars int
	err               error
}

// gatherInitSummary reads what the summary needs; it writes nothing.
func gatherInitSummary(ctx context.Context, env *archiveEnv, after *config.Settings, plan []config.KV, notes []string,
	base, claim string, ch initChoice, sv sessionSurvey) *initSummary {
	sum := &initSummary{home: env.home, s: after, plan: plan, notes: notes, claim: claim,
		proposes: ch.proposes, window: ch.window, proposeNow: ch.proposes && ch.proposeNow && ch.window != "",
		scheduler: initScheduler,
		setFile:   filepath.Join(filepath.Dir(base), "config.d", config.SetFile)}
	sum.setFileExists = pathExists(sum.setFile)
	sum.stateExists = pathExists(hookStateDir(env))
	sum.ledgerExists = pathExists(config.LedgerPath(env.home))
	if after.Store.Kind == "fs" {
		sum.storeNew = !pathExists(after.Store.Path)
	}
	sum.newClaim = claim == "" && ch.proposes
	if _, declared := after.Recur.Jobs[config.SyncJob]; declared || recurPlanned(plan) {
		sum.sched, sum.schedStale, sum.schedErr = planSchedule(env.home, after)
	}
	for _, target := range after.Learn.Targets {
		root, _ := review.RepoRoot(ctx, target)
		sum.contexts = append(sum.contexts, initContext{path: target, root: root})
	}
	if _, on := after.Harnesses[config.HarnessKiro]; on {
		if names, err := kiro.PowerSkills(recall.KiroPower()); err == nil {
			sum.kiroSkills = skillNames(names)
		}
	}
	sum.pace = sv.window(fmt.Sprintf("%dd", mapWindowDays))
	if ch.window != "" {
		sum.sessions = sv.window(ch.window)
	}
	sum.contextChars = loadedContextChars(after.Learn.Runner, env.home)
	sum.cli, sum.cliGap, sum.cliDefault = timerCLIGap(after, env.home, initScheduler, exec.LookPath)
	return sum
}

// schedChange is one job the scheduler would add, update, or remove.
type schedChange struct{ op, job string }

// planSchedule is what a sync of after's jobs would change, read only;
// stale is true when a sync would change anything, as doctor counts it.
func planSchedule(home string, after *config.Settings) (changes []schedChange, stale bool, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, false, err
	}
	setup, err := recur.LoadSetup(after, self, os.Getenv(config.EnvVar), home)
	if err != nil {
		return nil, false, err
	}
	sched, err := recur.New(initScheduler, setup)
	if err != nil {
		return nil, false, err
	}
	actions, err := sched.Sync(after.Recur.Jobs, true, io.Discard)
	if err != nil {
		return nil, false, err
	}
	re := replaced(actions)
	var out []schedChange
	// tz is listed only when it's the only change.
	tz := schedChange{}
	for _, a := range actions {
		if v, ok := strings.CutPrefix(a.What, "CRON_TZ="); ok {
			if tz.op = "timezone"; a.Op != "remove" {
				tz.job = v
			}
			continue
		}
		if a.Op == "rewrite" {
			out = append(out, schedChange{op: "rewrite"})
			continue
		}
		job := actionJob(a)
		if job == "" || (re[job] && a.Op == "remove") {
			continue
		}
		op := a.Op
		switch {
		case re[job]:
			op = "update"
		case op == "load":
			op = "add"
		}
		out = append(out, schedChange{op: op, job: job})
	}
	if tz.op != "" && len(out) == 0 {
		out = append(out, tz)
	}
	return out, len(actions) > 0, nil
}

// storeLabel names the store as the summary does: its directory, or its
// bucket.
func storeLabel(s *config.Settings, home string) string {
	if s.Store.Kind == "s3" {
		return "s3://" + s.Store.S3.Bucket + "/"
	}
	return tilde(s.Store.Path, home) + "/"
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// initWindows are the backfill windows init offers, in order.
var initWindows = []string{"7d", "30d", "90d", "all"}

// windowPhrase names a backfill window in a sentence.
func windowPhrase(w string) string {
	if w == "all" {
		return "every session on disk"
	}
	return "the last " + strings.TrimSuffix(w, "d") + " days"
}

// repoCount is a checkout the sessions on disk ran in.
type repoCount struct {
	root     string
	sessions int
}

// sessionSurvey is one read of the sessions on disk: the observe calls
// each backfill window needs, and the checkouts they ran in.
type sessionSurvey struct {
	windows map[string]sessionEstimate
	repos   []repoCount
	err     error
}

func (sv sessionSurvey) window(w string) sessionEstimate {
	if sv.err != nil {
		return sessionEstimate{err: sv.err}
	}
	return sv.windows[w]
}

// surveySessions reads every session on disk once, reading the store and
// the ledger without writing either. A store init reads only after the
// confirmation is left alone: the survey reads this machine's copies,
// pending/ and the local ledger, in its place.
func surveySessions(ctx context.Context, env *archiveEnv) sessionSurvey {
	runner, err := env.newRunner()
	if err != nil {
		return sessionSurvey{err: err}
	}
	cutoff, err := parseSince("all", env.clk.Now())
	var p *loop.ObservePass
	if err == nil {
		p, err = loop.PlanObserve(ctx, env.loop(), loop.ObserveOptions{Runner: runner, Since: cutoff, Open: surveyStores(ctx, env)})
	}
	if err != nil {
		return sessionSurvey{err: err}
	}
	return tallySurvey(ctx, env, p)
}

// surveyStores opens what the survey reads, read only.
func surveyStores(ctx context.Context, env *archiveEnv) func() (store.Store, *store.Pending, *learn.Ledger, error) {
	return func() (store.Store, *store.Pending, *learn.Ledger, error) {
		var err error
		if storeLater(env) {
			// Observations on disk count as observed; read them only where
			// they already are.
			var st store.Store = store.NewMem()
			var pending *store.Pending
			pendingDir, uploaded := config.PendingDir(env.home), config.UploadedDir(env.home)
			if pathExists(pendingDir) && pathExists(uploaded) {
				if pending, err = store.NewPending(pendingDir, uploaded, st); err != nil {
					return nil, nil, nil, err
				}
				st = pending
			}
			ledger, err := learn.LoadLedger(config.LedgerPath(env.home))
			return st, pending, ledger, err
		}
		st, err := initStore(ctx, env, true)
		if err != nil {
			return nil, nil, nil, err
		}
		if st == nil {
			return store.NewMem(), nil, &learn.Ledger{}, nil
		}
		ledger, _, err := learn.LoadStoreLedger(ctx, st)
		if err == nil && ledger == nil {
			ledger, err = learn.LoadLedger(config.LedgerPath(env.home))
		}
		return st, nil, ledger, err
	}
}

// tallySurvey counts each window's observe and judge calls, the pace
// window's owned sessions, and the sessions per repo.
func tallySurvey(ctx context.Context, env *archiveEnv, p *loop.ObservePass) sessionSurvey {
	now := env.clk.Now()
	cutoffs := map[string]string{}
	for _, w := range initWindows {
		if w != "all" {
			t, _ := parseSince(w, now)
			cutoffs[w] = t.UTC().Format("2006-01-02T15:04:05Z")
		}
	}
	sv := sessionSurvey{windows: map[string]sessionEstimate{}}
	pace := fmt.Sprintf("%dd", mapWindowDays)
	locate := learn.LocateCheckout(env.home)
	counts := map[string]int{}
	p.Each(func(s loop.PlannedSession) {
		in := func(w string) bool { return w == "all" || loop.InWindow(s.Events, cutoffs[w]) }
		o, jd, n, err := s.Mapper.WouldSend(ctx, s.Harness, s.Session, s.Events)
		for _, w := range initWindows {
			if !in(w) {
				continue
			}
			e := sv.windows[w]
			if err == nil {
				e.chars += n
				switch {
				case o:
					e.observe++
				case jd:
					e.judge++
				}
			}
			sv.windows[w] = e
		}
		if in(pace) {
			if owned, chars, err := s.Mapper.Owned(ctx, s.Harness, s.Session, s.Events); err == nil && owned {
				e := sv.windows[pace]
				e.owned++
				e.ownedChars += chars
				sv.windows[pace] = e
			}
		}
		for _, e := range s.Events {
			if e.CWD == "" {
				continue
			}
			if root, _ := locate(e.CWD); root != "" {
				counts[root]++
			}
			break
		}
	})
	for root, n := range counts {
		sv.repos = append(sv.repos, repoCount{root: root, sessions: n})
	}
	sort.Slice(sv.repos, func(a, b int) bool {
		if sv.repos[a].sessions != sv.repos[b].sessions {
			return sv.repos[a].sessions > sv.repos[b].sessions
		}
		return sv.repos[a].root < sv.repos[b].root
	})
	return sv
}

// writeInitSummary prints the summary screen to w, and only to w.
func writeInitSummary(w io.Writer, sum *initSummary) {
	v := newSummaryView(w, sum)
	v.turnsOn()
	v.leaves()
	v.redaction()
	v.cost()
	v.contextFiles()
	v.writes()
	v.undo()
}

// summaryView is what every section of the summary screen reads.
type summaryView struct {
	w                                         io.Writer
	sum                                       *initSummary
	s                                         *config.Settings
	home, cli, storeName, claimKey, state     string
	est                                       sessionEstimate
	calls                                     int
	observesNow, observes, foreign, proposals bool
	// proposesWeekly: something on this machine runs propose each week.
	proposesWeekly bool
	roots          []string
}

func (v *summaryView) t(path string) string { return tilde(path, v.home) }

func newSummaryView(w io.Writer, sum *initSummary) *summaryView {
	s, home := sum.s, sum.home
	t := func(path string) string { return tilde(path, home) }
	cli := config.DefaultCLI(s.Learn.Runner)
	if cli == "" {
		cli = s.Learn.Runner
	}
	storeName := storeLabel(s, home)
	claimKey := storeName + store.ReducerKey + " and " + storeName + store.ProposerKey
	state := t(hookStateDir(&archiveEnv{home: home})) + "/"
	est := sum.sessions
	calls := est.observe + est.judge
	observesNow := sum.window != "" && est.err == nil && calls > 0
	observes := s.Recur.JobRuns("observe")
	foreign := sum.claim != "" && sum.claim != s.Host
	// proposesWeekly: something on this machine runs propose each week.
	proposesWeekly := sum.proposes && s.Recur.JobRuns("propose")
	proposals := sum.proposeNow || proposesWeekly
	var roots []string
	for _, c := range sum.contexts {
		if c.root != "" && !containsString(roots, t(c.root)) {
			roots = append(roots, t(c.root))
		}
	}
	return &summaryView{w: w, sum: sum, s: s, home: home, cli: cli, storeName: storeName, claimKey: claimKey, state: state,
		est: est, calls: calls, observesNow: observesNow, observes: observes, foreign: foreign, proposals: proposals,
		proposesWeekly: proposesWeekly, roots: roots}
}

// turnsOn prints the header and what turns on.
func (v *summaryView) turnsOn() {
	w, sum, s, t, claimKey, foreign, roots := v.w, v.sum, v.s, v.t, v.claimKey, v.foreign, v.roots
	fmt.Fprintf(w, "recall init on %s\n", s.Host)

	fmt.Fprintln(w, "\nTurns on:")
	on := 0
	for _, kv := range sum.plan {
		if (strings.HasPrefix(kv.Key, "recur.") && strings.HasSuffix(kv.Key, ".command")) || kv.Key == "recur.env" || kv.Key == "store.path" {
			continue
		}
		on++
		if kv.Key == "learn.runner" {
			continue // the runner line says it
		}
		fmt.Fprintf(w, "  - %s\n", kv.Why)
	}
	if on == 0 {
		fmt.Fprintln(w, "  - nothing new; every key init would choose is already set")
	}
	switch {
	case foreign:
		fmt.Fprintf(w, "  - %s is this store's proposing machine; this machine observes and archives only; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", sum.claim, sum.claim)
	case sum.join:
		fmt.Fprintln(w, "  - this machine archives and observes only; init reads which machines archive to the store and which proposes once you confirm")
	case sum.newClaim && sum.storeLater:
		fmt.Fprintf(w, "  - this machine becomes the store's proposing machine unless another machine claimed it first; "+
			"init reads the claim from %s once you confirm\n", claimKey)
	case sum.newClaim:
		fmt.Fprintln(w, "  - this machine becomes the store's proposing machine; any other machine only uploads its sessions")
	case sum.proposes:
		fmt.Fprintln(w, "  - this machine stays the store's proposing machine")
	}
	if sum.proposeNow {
		how := "a local branch"
		if s.Learn.Review == "pr" {
			how = "a pull request"
		}
		where := append([]string{}, roots...)
		for _, r := range s.Learn.Repos {
			if !containsString(where, t(r)) {
				where = append(where, t(r))
			}
		}
		if len(where) == 0 {
			fmt.Fprintf(w, "  - proposals will be sent right after the report, as %s, once a context file is in a git checkout\n", how)
		} else {
			fmt.Fprintf(w, "  - proposals will be sent right after the report: %s in %s\n", how, strings.Join(where, ", "))
		}
	}
	for _, note := range sum.notes {
		fmt.Fprintf(w, "  - kept: %s\n", note)
	}
	if r := s.Learn.Runner; r != "" {
		v.runnerLine(r)
	}
	if sum.cliGap != "" && sum.cliDefault != "" {
		fmt.Fprintf(w, "  - warning: recur.env sets no PATH, and the scheduler's default, %s, leaves out %s, where %s is, so the timer can't run it; add a PATH to recur.env\n",
			sum.cliDefault, t(sum.cliGap), sum.cli)
	} else if sum.cliGap != "" {
		fmt.Fprintf(w, "  - warning: the timer's PATH in recur.env leaves out %s, where %s is, so the timer can't run it; add that directory to recur.env\n",
			t(sum.cliGap), sum.cli)
	}
}

// runnerLine prints which agent runs recall's prompts, and how init got it.
func (v *summaryView) runnerLine(r string) {
	w, sum, s := v.w, v.sum, v.s
	how := "learn.runner's default for the enabled harnesses"
	planned := false
	for _, kv := range sum.plan {
		if kv.Key == "learn.runner" {
			how, planned = kv.Why, true
		}
	}
	if !planned && sum.runnerSet {
		how = "as configured"
	}
	if _, on := s.Harnesses[r]; !planned && sum.runnerSet && !on && config.DefaultCLI(r) != "" {
		how += ", though " + r + " isn't enabled here"
	}
	var others []string
	for _, name := range config.KnownEnabled(s.Harnesses) {
		if name != r {
			others = append(others, name)
		}
	}
	line := fmt.Sprintf("  - runner: %s, %s; observe, propose, and apply call %s", r, how, v.cli)
	if len(others) > 0 {
		line += ", and " + joinAnd(others) + " sessions are only archived and observed"
	}
	fmt.Fprintln(w, line)
}

// leaves prints what leaves this machine.
func (v *summaryView) leaves() {
	w, s, cli, storeName, observesNow, observes, proposals := v.w, v.s, v.cli, v.storeName, v.observesNow, v.observes, v.proposals
	fmt.Fprintln(w, "\nLeaves this machine:")
	if observes || observesNow {
		how := "unredacted"
		if s.Archive.Redact {
			how = "redacted"
		}
		fmt.Fprintf(w, "  - each session observed sends its full text, %s, to the model through %s\n", how, cli)
	}
	if proposals {
		fmt.Fprintf(w, "  - each proposal sends the stored observations and your context files to the model through %s\n", cli)
	}
	fmt.Fprintf(w, "  - one short test prompt goes to the model through %s, to check it answers\n", cli)
	if s.Store.Kind == "s3" {
		profile := "profile " + s.Store.S3.Profile
		if s.Store.S3.Profile == "" {
			profile = "the default credential chain"
		}
		fmt.Fprintf(w, "  - archives and observations go to %s, with %s\n", storeName, profile)
	}
	if proposals && s.Learn.Review == "pr" {
		fmt.Fprintln(w, "  - proposals go up as pull requests to each repo's remote")
	}
	if s.Store.Kind == "fs" {
		fmt.Fprintf(w, "  - not the store: it is the local directory %s\n", storeName)
	}
}

// redaction prints the redaction paragraph.
func (v *summaryView) redaction() {
	w, s := v.w, v.s
	text := "Redaction: off (archive-chats.redact = false); weekly archives, stored observations, and the\n" +
		"  session text sent to the model keep secret-shaped text as it is."
	if s.Archive.Redact {
		text = "Redaction: on. Secret-shaped text (cloud and API keys, private key blocks, credential headers, JWTs,\n" +
			"  and passwords in URLs, flags, and assignments) becomes [REDACTED:<kind>] in weekly archives,\n" +
			"  stored observations, and the session text sent to the model; a secret in any other shape gets\n" +
			"  through. Turn it off: `recall config set archive-chats.redact false`"
	}
	// narrower than the hand wrap
	if width := stdoutWidth(); width > 0 && width < 100 {
		text = wrap.Hang(strings.ReplaceAll(text, "\n  ", " "), 2, width)
	}
	fmt.Fprintf(w, "\n%s\n", text)
}

// cost prints the cost now and per week.
func (v *summaryView) cost() {
	w, sum, s, storeName, est, calls, observesNow, observes, proposesWeekly := v.w, v.sum, v.s, v.storeName, v.est, v.calls, v.observesNow, v.observes, v.proposesWeekly
	fmt.Fprintln(w, "\nCost:")
	switch {
	case sum.window == "":
		fmt.Fprintln(w, "  - now: nothing; you chose not to observe now")
	case est.err != nil:
		fmt.Fprintf(w, "  - now: couldn't count the sessions on disk: %v\n", est.err)
	case calls == 0:
		fmt.Fprintf(w, "  - now: nothing from %s needs observing\n", windowPhrase(sum.window))
	default:
		fmt.Fprintf(w, "  - now: %d session(s) from %s to observe and %d to judge against your rules: %s; init runs them once you confirm\n",
			est.observe, windowPhrase(sum.window), est.judge, mapEstimate(s, calls, est.chars, sum.contextChars))
	}
	pace := sum.pace
	weekly := (pace.owned*7 + mapWindowDays - 1) / mapWindowDays
	switch {
	case !observes && !proposesWeekly:
		fmt.Fprintln(w, "  - per week: nothing runs on its own")
	case !observes:
		fmt.Fprintln(w, "  - per week: no observe calls")
	case pace.err != nil || weekly == 0:
		basis := "price"
		if config.Prices().NoPrice(s.Learn.Runner, s.Learn.ObserveModel) != "" {
			basis = "estimate"
		}
		fmt.Fprintf(w, "  - per week: one observe call per session you type into; no session in the last %d days to %s from\n", mapWindowDays, basis)
	default:
		fmt.Fprintf(w, "  - per week: about %d session(s) at your last %d days' pace: %s\n", weekly, mapWindowDays,
			mapEstimate(s, weekly, pace.ownedChars*weekly/pace.owned, sum.contextChars))
	}
	if proposesWeekly {
		fmt.Fprintln(w, "  - per week, on this machine: one propose and one apply model call")
	}
	if sum.storeLater && (observes || observesNow) {
		fmt.Fprintf(w, "  - counted from this machine's copies of the observations; init reads the ones in %s once you confirm, "+
			"and observes nothing the store already holds\n", storeName)
	}
	if sum.s3 {
		fmt.Fprintf(w, "  - S3 storage: about %s of archives a week from this machine, about $%.2f a month after a year at S3 Standard\n",
			archive.Human(sum.s3Weekly), archive.YearCost(sum.s3Weekly, archive.S3PricePerGB))
		fmt.Fprintln(w, "  - S3 keeps every object: recall sets no lifecycle rule, and docs/store.md names the prefixes one may expire")
	}
}

// contextFiles prints where each context file lives.
func (v *summaryView) contextFiles() {
	w, sum, t := v.w, v.sum, v.t
	if len(sum.contexts) > 0 {
		fmt.Fprintln(w, "\nContext files:")
	}
	for _, c := range sum.contexts {
		if c.root != "" {
			fmt.Fprintf(w, "  - %s: in the git checkout %s\n", t(c.path), t(c.root))
		} else {
			fmt.Fprintf(w, "  - %s: not in a git checkout, and review needs one; fix: %s\n", t(c.path), gitInitFix(c.path, v.home))
		}
	}
}

// writes prints each file init writes.
func (v *summaryView) writes() {
	w, sum, s, home, t, storeName, claimKey, state, observesNow, roots := v.w, v.sum, v.s, v.home, v.t, v.storeName, v.claimKey, v.state, v.observesNow, v.roots
	fmt.Fprintln(w, "\nWrites:")
	if len(sum.plan) > 0 {
		keys := make([]string, len(sum.plan))
		for i, kv := range sum.plan {
			keys[i] = kv.Key
		}
		fmt.Fprintf(w, "  - %s: %s\n", t(sum.setFile), strings.Join(keys, ", "))
	}
	if s.Store.Kind == "fs" && sum.storeNew {
		fmt.Fprintf(w, "  - %s: the store's directory\n", storeName)
	}
	switch {
	case sum.join:
		fmt.Fprintln(w, "  - this machine archives and observes only; init reads which machines archive to the store and which proposes once you confirm")
	case sum.newClaim && sum.storeLater:
		fmt.Fprintf(w, "  - %s: name this machine as the store's proposing machine, unless another machine claimed it first\n", claimKey)
	case sum.newClaim:
		fmt.Fprintf(w, "  - %s: name this machine as the store's proposing machine\n", claimKey)
	}
	fmt.Fprintf(w, "  - %s: the rules in your context files\n", t(config.LedgerPath(home)))
	if sum.schedErr != nil {
		if crontabUnreadable(sum.schedErr) {
			fmt.Fprintf(w, "  - your crontab: couldn't read it (%v), so init installs no timer\n", sum.schedErr)
		} else {
			fmt.Fprintf(w, "  - init installs no timer: %v\n", sum.schedErr)
		}
		if recurPlanned(sum.plan) {
			if sum.scheduler == "launchd" {
				fmt.Fprintf(w, "  - %s keeps its current jobs until `recall recur sync` succeeds\n", t(recur.AgentsDir(home)))
			} else {
				fmt.Fprintln(w, "  - your crontab keeps its current lines until `recall recur sync` can read it")
			}
		}
	}
	for _, c := range sum.sched {
		switch {
		case c.op == "rewrite":
			fmt.Fprintln(w, "  - your crontab: moves recall's block back to the end")
			continue
		case c.op == "timezone" && c.job != "":
			fmt.Fprintf(w, "  - your crontab: runs recall's lines in CRON_TZ=%s\n", c.job)
			continue
		case c.op == "timezone":
			fmt.Fprintln(w, "  - your crontab: drops CRON_TZ from recall's lines")
			continue
		}
		what := "the recur job " + c.job
		if c.job == config.SyncJob {
			what = "the timer"
		}
		verb := map[string]string{"add": "adds", "update": "updates", "remove": "removes"}[c.op]
		if sum.scheduler == "launchd" {
			fmt.Fprintf(w, "  - %s/%s.%s.plist: %s %s\n", t(recur.AgentsDir(home)), config.RecurPrefix, c.job, verb, what)
		} else {
			fmt.Fprintf(w, "  - your crontab: %s the line for %s, which runs `recall recur run %s`\n", verb, what, c.job)
		}
	}
	if sum.kiroSkills != "" {
		fmt.Fprintf(w, "  - Kiro CLI's powers: the %s, through `%s powers install`\n", sum.kiroSkills, kiroPowerCLI)
	}
	switch {
	case observesNow:
		fmt.Fprintf(w, "  - observations in %s, and state in %s\n", storeName, state)
	case sum.proposeNow:
		fmt.Fprintf(w, "  - state in %s\n", state)
	}
	if sum.proposeNow && s.Learn.Review == "branch" {
		for _, root := range roots {
			fmt.Fprintf(w, "  - %s/.git/: a review branch with the proposals\n", root)
		}
	}
}

// undo prints how to undo it.
func (v *summaryView) undo() {
	w, sum, s, home, t, claimKey, state := v.w, v.sum, v.s, v.home, v.t, v.claimKey, v.state
	fmt.Fprintln(w, "\nUndo:")
	if len(sum.plan) > 0 {
		if sum.setFileExists {
			fmt.Fprintf(w, "  - remove the keys above from %s\n", t(sum.setFile))
		} else {
			fmt.Fprintf(w, "  - `rm %s`\n", t(sum.setFile))
		}
	}
	var dirs []string
	if s.Store.Kind == "fs" && sum.storeNew {
		dirs = append(dirs, t(s.Store.Path))
	}
	if !sum.stateExists {
		dirs = append(dirs, strings.TrimSuffix(state, "/"))
	} else if !sum.ledgerExists {
		fmt.Fprintf(w, "  - `rm %s`\n", t(config.LedgerPath(home)))
	}
	if len(dirs) > 0 {
		fmt.Fprintf(w, "  - `rm -r %s`\n", strings.Join(dirs, " "))
	}
	if sum.newClaim && !(s.Store.Kind == "fs" && sum.storeNew) {
		fmt.Fprintf(w, "  - delete %s\n", claimKey)
	}
	if len(sum.sched) > 0 {
		var added, removed []string
		for _, c := range sum.sched {
			if c.op == "rewrite" || c.op == "timezone" {
				continue
			}
			name := c.job
			if c.job == config.SyncJob {
				name = "the timer"
			}
			if c.op == "remove" {
				removed = append(removed, name)
			} else if !containsString(added, name) {
				added = append(added, name)
			}
		}
		var does []string
		if len(added) > 0 {
			does = append(does, "removes "+strings.Join(added, ", "))
		}
		if len(removed) > 0 {
			does = append(does, "puts back "+strings.Join(removed, ", "))
		}
		if len(does) > 0 {
			fmt.Fprintf(w, "  - then `recall config doctor`, which %s when you say yes\n", strings.Join(does, " and "))
		}
	}
	if sum.kiroSkills != "" {
		fmt.Fprintf(w, "  - `%s powers uninstall recall`\n", kiroPowerCLI)
	}
	if sum.mayCreate {
		b := s.Store.S3.Bucket
		fmt.Fprintf(w, "  - if init creates s3://%s, it stays until you delete it: `aws s3api delete-bucket --bucket %s --region %s`, once it is empty\n", b, b, s.Store.S3.Region)
	}
	if len(sum.awsCalls) > 0 {
		fmt.Fprintln(w, "\nAWS calls, after you confirm:")
		for i, c := range sum.awsCalls {
			fmt.Fprintf(w, "  %d. %s\n", i+1, c)
		}
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
