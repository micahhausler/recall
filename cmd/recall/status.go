package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/store/s3setup"
	"github.com/micahhausler/recall/internal/wrap"
	"github.com/spf13/cobra"
)

const statusUsage = `Usage:
  recall status    what is on, the store and its settings, this machine's
                   uploads, the timer and its last run, the proposing
                   machine, and pending proposals; changes nothing and calls
                   no model. A shared store is read with the run profile.
`

// statusDeps are what status reads besides the settings; tests swap them.
type statusDeps struct {
	base      string
	scheduler string
	self      string
	loc       *time.Location
	// openStore returns nil, nil for a store that doesn't exist yet.
	openStore func(context.Context, *archiveEnv) (store.Store, error)
	// loadAWS loads the s3 store's AWS config, which retrieves no
	// credentials; nil skips the lines.
	loadAWS func(context.Context, config.S3Settings) (aws.Config, error)
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:  "status",
		Long: statusUsage,
		Args: exactly(0),
		RunE: func(*cobra.Command, []string) error { return exit(cmdStatus()) },
	}
}

func cmdStatus() int {
	env, err := loadArchiveEnv()
	if err != nil {
		home, _ := os.UserHomeDir()
		fmt.Fprintf(os.Stderr, "recall: %s\n", scrubStatus(errText(err), home))
		return 2
	}
	self, err := selfPath()
	if err != nil {
		return fail(err)
	}
	deps := statusDeps{
		base:      config.DefaultBase(env.home),
		scheduler: recur.ForOS(),
		self:      self,
		loc:       time.Local,
		openStore: func(ctx context.Context, env *archiveEnv) (store.Store, error) {
			return initStore(ctx, env, true)
		},
		loadAWS: store.AWSConfig,
	}
	writeStatus(context.Background(), os.Stdout, env, deps)
	return 0
}

// statusFacts is everything status prints, read once.
type statusFacts struct {
	base, missing string
	host          string
	store         storeFacts
	agents        []string
	uploads       []uploadFacts
	claim         string // "" for none
	claimKnown    bool   // false when the store is down
	proposesHere  bool   // claimKnown && claim != "" && claim == host
	timer         timerFacts
	timerOff      bool
	steps         []stepFacts
	sync          runFacts
	imports       []importFacts
	pending       int
	pendingErr    error
	waitingErr    error
	failures      loop.Failures
	failuresErr   error
}

type storeFacts struct {
	kind, path, bucket, region, profile string
	missing                             bool  // fs store not created yet
	err                                 error // unreachable
	aws                                 *awsFacts
}

// awsFacts is the s3 store's AWS config; nil when not loaded.
type awsFacts struct {
	err     error
	region  string
	account string
	named   bool // the config names the account
}

type uploadFacts struct {
	harness string
	weeks   int
	last    string
	err     error
}

type timerFacts struct {
	scheduler  string
	err        error
	unreadable bool // the scheduler answered, but its jobs couldn't be read
	changes    []recur.Change
	stale      bool
	jobs       int
}

type stepFacts struct {
	step     string
	notHere  bool // propose, on a machine that doesn't
	jobs     []stepJob
	schedule string
	last     runFacts
}

// stepJob is a job that runs a step, and the other steps it runs.
type stepJob struct {
	name string
	also []string
}

type runFacts struct {
	ran  bool
	when time.Time
	note string
	// details say why each step of the whole sync failed or held proposals.
	details []string
}

type importFacts struct {
	name string
	last runFacts
}

// writeStatus prints the report; every failure is a line, never a stop.
func writeStatus(ctx context.Context, w io.Writer, env *archiveEnv, d statusDeps) {
	gatherStatus(ctx, env, d).write(w, env.home, d.loc, stdoutWidth())
}

// gatherStatus reads everything status prints, in print order.
func gatherStatus(ctx context.Context, env *archiveEnv, d statusDeps) statusFacts {
	s := env.settings
	f := statusFacts{base: d.base, missing: missingNote(d.base), host: s.Host, agents: env.harnessNames()}
	f.store = storeFacts{
		kind:    s.Store.Kind,
		path:    s.Store.Path,
		bucket:  s.Store.S3.Bucket,
		region:  s.Store.S3.Region,
		profile: s.Store.S3.Profile,
	}

	// The first store read decides reachability; after a failure nothing
	// else asks the store.
	var st store.Store
	var err error
	if d.openStore != nil {
		st, err = d.openStore(ctx, env)
	}
	if err == nil && st != nil {
		f.claim, err = loop.ReadClaim(ctx, st)
	}
	switch {
	case err != nil:
		st, f.store.err = nil, err
	case st == nil && s.Store.Kind == "fs":
		f.store.missing = true
	}
	f.claimKnown = f.store.err == nil
	f.proposesHere = f.claimKnown && f.claim != "" && f.claim == s.Host
	if s.Store.Kind == "s3" && d.loadAWS != nil {
		cfg, err := d.loadAWS(ctx, s.Store.S3)
		f.store.aws = &awsFacts{err: err, region: cfg.Region}
		if err == nil {
			f.store.aws.account, f.store.aws.named = s3setup.ConfigAccount(cfg, s.Store.S3.Profile)
		}
	}

	if st != nil {
		for _, h := range env.harnesses {
			u := uploadFacts{harness: h.Name()}
			keys, err := st.List(ctx, h.Name()+"/"+s.Host+"/")
			u.err = err
			for _, k := range keys {
				if _, _, w, ok := archive.ParseKey(k); ok {
					u.weeks++
					u.last = w.String()
				}
			}
			f.uploads = append(f.uploads, u)
		}
	}

	jobs := s.Recur.Jobs
	f.timer = timerFacts{scheduler: d.scheduler, jobs: len(jobs)}
	plan, sched, err := recur.PlanSync(s, d.scheduler, d.self, os.Getenv(config.EnvVar), env.home)
	f.timer.err, f.timer.unreadable = err, err != nil && sched != nil
	if err == nil {
		f.timer.stale, f.timer.changes = plan.Stale(), plan.Changes
	}

	// timerOff: the timer is declared and turned off, so plain init won't ask.
	f.timerOff = s.Recur.Off[config.SyncJob].Source.File != ""
	steps := config.LoopStepsOn(config.SharedStore(s.Store.Kind))
	// claim != host, as before: an empty host with no claim lists propose.
	notHere := func(step string) bool { return step == "propose" && f.claimKnown && f.claim != s.Host }
	for _, step := range steps {
		sf := stepFacts{step: step, notHere: notHere(step)}
		if sf.notHere {
			f.steps = append(f.steps, sf)
			continue
		}
		names := coveringJobs(jobs, step)
		if len(names) > 0 {
			sf.schedule = jobs[names[0]].Schedule
			sf.last = lastRunFacts(env, runSource{job: names[0]})
		}
		for _, n := range names {
			j := stepJob{name: n}
			for _, other := range steps {
				if other != step && !notHere(other) && config.RunsStep(jobs[n].Command, other) {
					j.also = append(j.also, other)
				}
			}
			sf.jobs = append(sf.jobs, j)
		}
		f.steps = append(f.steps, sf)
	}

	f.sync = lastRunFacts(env, runSource{syncStep: syncAll})
	for _, name := range importNames(env) {
		i := importFacts{name: name}
		if f.proposesHere {
			i.last = lastRunFacts(env, runSource{syncStep: "import " + name})
		}
		f.imports = append(f.imports, i)
	}

	f.pending, f.pendingErr = pendingProposals(ctx, st, config.LedgerPath(env.home), s.Host, f.claim)
	f.waitingErr = loop.Waiting(env.loop())
	f.failures, f.failuresErr = loop.LoadFailures(env.home)
	return f
}

// lastRunFacts is the one place status learns when a step last ran.
func lastRunFacts(env *archiveEnv, src runSource) runFacts {
	switch {
	case src.job != "":
		when, note, ran := lastJobRun(filepath.Join(recur.StateDir(env.home), src.job+".log"))
		return runFacts{ran: ran, when: when, note: note}
	case src.syncStep != "":
		return lastSyncRun(env, src.syncStep)
	}
	return runFacts{}
}

// lastSyncRun is one step of the last `recall sync`, or all of it.
func lastSyncRun(env *archiveEnv, name string) runFacts {
	st, ok := loadSyncState(config.SyncStatePath(env.home))
	if !ok {
		return runFacts{}
	}
	if name != syncAll {
		for _, step := range st.Steps {
			if step.Step == name {
				return runFacts{ran: true, when: step.Time, note: ", " + step.Result}
			}
		}
		return runFacts{}
	}
	var parts, details []string
	for _, step := range st.Steps {
		parts = append(parts, step.Step+" "+step.Result)
		if step.Detail != "" && (step.Result == resultFailed || step.Result == resultHeld) {
			details = append(details, step.Step+": "+step.Detail)
		}
	}
	return runFacts{ran: true, when: st.Started, note: ": " + strings.Join(parts, ", "), details: details}
}

// statusPrinter writes status lines, each label in a column of ten.
type statusPrinter struct {
	w     io.Writer
	width int
	home  string
	loc   *time.Location
}

func (p statusPrinter) line(label, format string, a ...any) {
	row := fmt.Sprintf("%-10s %s", label, fmt.Sprintf(format, a...))
	fmt.Fprintln(p.w, wrap.Hang(row, max(len(label), 10)+1, p.width))
}

func (p statusPrinter) more(format string, a ...any) { p.line("", format, a...) }

func (p statusPrinter) clean(err error) string { return scrubStatus(firstLine(err), p.home) }

func (p statusPrinter) at(t time.Time) string { return t.In(p.loc).Format("2006-01-02 15:04") }

// write prints the report from f.
func (f statusFacts) write(w io.Writer, home string, loc *time.Location, width int) {
	p := statusPrinter{w: w, width: width, home: home, loc: loc}
	p.line("config:", "%s%s", tilde(f.base, home), f.missing)
	p.line("host:", "%s", f.host)
	f.printStore(p)
	f.printAgents(p)
	f.printUploads(p)
	f.printProposing(p)
	f.printTimer(p)
	f.printSteps(p)
	f.printSync(p)
	f.printFailures(p)
	f.printImports(p)
	f.printProposals(p)
	f.printWaiting(p)
}

func (f statusFacts) printStore(p statusPrinter) {
	s := f.store
	where := tilde(s.path, p.home)
	if s.kind == "s3" {
		where = "s3://" + s.bucket
		if s.region != "" {
			where += " (" + s.region + ")"
		}
	}
	switch {
	case s.err != nil:
		where += "; unreachable: " + p.clean(s.err)
	case s.missing:
		where += " (not created yet)"
	}
	p.line("store:", "%s, %s", s.kind, where)
	if s.kind != "s3" {
		return
	}
	p.more("profile: %s", orBlank(s.profile, "the default credential chain"))
	if s.aws == nil {
		return
	}
	switch {
	case s.aws.err != nil:
		p.more("aws config: %s", scrubStatus(s3setup.SDKLine(s.aws.err), p.home))
		return
	case s.aws.region == "" && s.region == "":
		p.more("region: none; `recall config set store.s3.region <region>`")
	}
	if s.aws.named {
		p.more("account: %s, from the config; `recall config doctor` checks the credentials can write", s.aws.account)
	} else {
		p.more("account: not named in the config or environment; `recall config doctor` checks the credentials can write")
	}
}

func (f statusFacts) printAgents(p statusPrinter) {
	if len(f.agents) == 0 {
		p.line("agents:", "none enabled")
		return
	}
	p.line("agents:", "%s", strings.Join(f.agents, ", "))
	name := "<name>"
	if len(f.agents) == 1 {
		name = f.agents[0]
	}
	p.more("off: `recall config set harness.%s.enabled false`", name)
}

func (f statusFacts) printUploads(p statusPrinter) {
	for _, u := range f.uploads {
		switch {
		case u.err != nil:
			p.more("%s uploads: %s", u.harness, p.clean(u.err))
		case u.weeks == 0:
			p.more("%s uploads: none from %s yet", u.harness, f.host)
		default:
			p.more("%s uploads: %d %s from %s, the last %s", u.harness, u.weeks, plural(u.weeks, "week", "weeks"), f.host, u.last)
		}
	}
}

func (f statusFacts) printProposing(p statusPrinter) {
	switch {
	case !f.claimKnown:
		p.line("proposing:", "unknown; the store is unreachable")
	case f.claim == "":
		p.line("proposing:", "none yet; `recall init --claim` makes this machine the proposing one")
	case f.proposesHere:
		p.line("proposing:", "this machine")
	default:
		p.line("proposing:", "%s, not this machine", f.claim)
	}
}

func (f statusFacts) printTimer(p statusPrinter) {
	t := f.timer
	switch {
	case t.err != nil && !t.unreadable:
		p.line("timer:", "%s: %s", t.scheduler, p.clean(t.err))
	case t.err != nil:
		p.line("timer:", "%s, unreadable: %s", t.scheduler, p.clean(t.err))
	case t.stale:
		does, _ := timerFix(t.changes)
		p.line("timer:", "%s, out of date; `recall recur sync` %s", t.scheduler, does)
	case t.jobs == 0:
		p.line("timer:", "none")
	default:
		p.line("timer:", "%s, %d %s installed", t.scheduler, t.jobs, plural(t.jobs, "job", "jobs"))
	}
}

func (f statusFacts) printSteps(p statusPrinter) {
	for _, sf := range f.steps {
		label := sf.step + ":"
		switch {
		case sf.notHere && f.claim == "":
			p.line(label, "no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine")
			continue
		case sf.notHere:
			p.line(label, "not this machine; %s proposes", f.claim)
			continue
		case len(sf.jobs) == 0 && f.timerOff:
			p.line(label, "off; `recall init --reconfigure` turns the timer back on")
			continue
		case len(sf.jobs) == 0:
			p.line(label, "off; `recall init` offers the timer")
			continue
		}
		last := "never run"
		if sf.last.ran {
			last = "last run " + p.at(sf.last.when) + sf.last.note
		}
		p.line(label, "timer job %s (%s), %s", sf.jobs[0].name, sf.schedule, last)
		var off []string
		for _, j := range sf.jobs {
			off = append(off, "`recall config set recur.jobs."+j.name+".enabled false`")
		}
		p.more("off: %s, then `recall recur sync`", strings.Join(off, ", "))
		for _, j := range sf.jobs {
			if len(j.also) > 0 {
				p.more("turning off job %s also turns off %s", j.name, strings.Join(j.also, " and "))
			}
		}
	}
}

func (f statusFacts) printSync(p statusPrinter) {
	if f.sync.ran {
		p.line("sync:", "last run %s%s", p.at(f.sync.when), f.sync.note)
		for _, d := range f.sync.details {
			p.more("%s", scrubStatus(d, p.home))
		}
	} else {
		p.line("sync:", "never run; `recall sync` runs each step that's due")
	}
}

// printFailures names the sessions observe failed to map, at most
// shownFailures of them.
func (f statusFacts) printFailures(p statusPrinter) {
	if f.failuresErr != nil {
		p.line("failing:", "unknown: %s", p.clean(f.failuresErr))
		return
	}
	if len(f.failures) == 0 {
		return
	}
	labels := slices.Sorted(maps.Keys(f.failures))
	p.line("failing:", "%d session(s) observe failed to map; it tries them after the rest", len(labels))
	for i, l := range labels {
		if i == shownFailures {
			p.more("and %d more", len(labels)-i)
			break
		}
		if fl := f.failures[l]; fl.Held() {
			p.more("%s: skipped until it changes, after %d failed passes: %s", l, fl.Tries, scrubStatus(fl.Err, p.home))
		} else {
			p.more("%s: %s", l, scrubStatus(fl.Err, p.home))
		}
	}
}

const shownFailures = 5

func (f statusFacts) printImports(p statusPrinter) {
	if len(f.imports) == 0 {
		return
	}
	p.line("imports:", "run by `recall sync` on the proposing machine")
	for _, i := range f.imports {
		switch {
		case !f.claimKnown:
			p.more("%s: unknown; the store is unreachable", i.name)
		case f.claim == "":
			p.more("%s: skipped here; no machine proposes for this store yet, and `recall init --claim` makes this one the proposing machine", i.name)
		case !f.proposesHere:
			p.more("%s: run by %s, skipped here", i.name, f.claim)
		case i.last.ran:
			p.more("%s: last run %s%s", i.name, p.at(i.last.when), i.last.note)
		default:
			p.more("%s: never run by `recall sync`", i.name)
		}
	}
}

func (f statusFacts) printProposals(p statusPrinter) {
	switch {
	case f.pendingErr != nil:
		p.line("proposals:", "unknown: %s", p.clean(f.pendingErr))
	case !f.claimKnown && f.pending == 0:
		p.line("proposals:", "unknown; the store is unreachable")
	case !f.claimKnown:
		p.line("proposals:", "%d pending in this machine's copy; the store is unreachable", f.pending)
	case f.pending == 0:
		p.line("proposals:", "none pending")
	default:
		p.line("proposals:", "%d pending; `recall proposals` lists them", f.pending)
	}
}

func (f statusFacts) printWaiting(p statusPrinter) {
	if f.waitingErr != nil {
		p.line("waiting:", "%s", p.clean(f.waitingErr))
	}
}

func orBlank(v, blank string) string {
	if v == "" {
		return blank
	}
	return v
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// coveringJobs are the declared jobs, by name, whose command runs step.
func coveringJobs(jobs map[string]config.Job, step string) []string {
	var out []string
	for _, name := range sortedNames(jobs) {
		if config.RunsStep(jobs[name].Command, step) {
			out = append(out, name)
		}
	}
	return out
}

// runSource is where a step's last run is recorded: a recur job's log or a
// step of the last `recall sync`.
type runSource struct {
	job, syncStep string
}

// syncAll is the whole last sync, as a syncStep.
const syncAll = "*"

// lastJobRun reads the newest start marker in a job's log and its exit.
func lastJobRun(path string) (when time.Time, note string, ok bool) {
	for _, l := range tailLines(path) {
		f := strings.Fields(l)
		if len(f) < 4 || f[0] != "===" {
			continue
		}
		t, err := time.Parse(time.RFC3339, f[1])
		if err != nil {
			continue
		}
		switch f[2] {
		case "start":
			when, note, ok = t, ", no exit recorded", true
		case "exit":
			if _, err := strconv.Atoi(f[3]); err != nil {
				continue
			}
			// A long run's start marker is before the tail.
			if !ok {
				when, ok = t, true
			}
			note = ", exit " + f[3]
		}
	}
	return when, note, ok
}

// tailLines is the last 64 KiB of a file, as lines.
func tailLines(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const max = 64 << 10
	if fi, err := f.Stat(); err == nil && fi.Size() > max {
		if _, err := f.Seek(fi.Size()-max, io.SeekStart); err != nil {
			return nil
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	return strings.Split(string(data), "\n")
}

// pendingProposals counts pending reviews on the ledger a sync would load,
// or on the local copy with no store.
func pendingProposals(ctx context.Context, st store.Store, local, host, reducer string) (int, error) {
	var l *learn.Ledger
	var err error
	if st != nil {
		l, err = learn.PeekLedger(ctx, st, local, host, reducer)
	} else {
		l, err = learn.LoadLedger(local)
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, rv := range l.Reviews {
		if rv.Verdict == review.Pending {
			n++
		}
	}
	return n, nil
}

// scrubStatus keeps the home directory out of a line; ARNs and account
// IDs stay, to debug by.
func scrubStatus(msg, home string) string {
	home = filepath.Clean(home)
	if home == "/" || home == "." {
		return msg
	}
	var b strings.Builder
	for {
		i := strings.Index(msg, home)
		if i < 0 {
			b.WriteString(msg)
			return b.String()
		}
		end := i + len(home)
		whole := (i == 0 || !pathByte(msg[i-1])) && (end == len(msg) || msg[end] == '/' || !pathByte(msg[end]))
		b.WriteString(msg[:i])
		if whole {
			b.WriteString("~")
		} else {
			b.WriteString(home)
		}
		msg = msg[end:]
	}
}

// pathByte is a byte that continues a path element.
func pathByte(c byte) bool {
	return c == '/' || c == '.' || c == '-' || c == '_' || c == '@' || c == '+' || c == '~' ||
		'0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
