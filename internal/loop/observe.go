package loop

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/evidence"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/lint"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// ObserveOptions are what one observe pass reads.
type ObserveOptions struct {
	Runner   model.Runner
	Since    time.Time // zero reads everything
	Limit    int
	Idle     time.Duration
	Archives bool
	// Open, when set, supplies the store and ledger (init's read-only survey).
	Open func() (store.Store, *store.Pending, *learn.Ledger, error)
}

// ObserveResult is what an observe pass did, or a dry run would do.
type ObserveResult struct {
	Observed, Judged, Cached, Skipped, Failed, Held, Partial int
	Chars                                                    int // dry run: input the calls would send
	Notes                                                    int // dry run: native notes it would read
	Usage                                                    model.Usage
	Waiting                                                  int // objects not yet uploaded
}

// mapJob is one session waiting for the map step.
type mapJob struct {
	m       *learn.Mapper
	harness string
	session string
	// load reads the session's events; name is what a read error names.
	load     func() ([]events.Event, error)
	name     string
	label    string
	readFrom string // the archive key, for a session read from the store
}

// mapRun is one observe pass: the counts it reports and the failure
// streak that stops it. Workers share it under mu.
type mapRun struct {
	mu sync.Mutex
	// mapped sessions were observed; judged ones were only judged against
	// rules, their observations already cached.
	mapped, judged, cached, skipped, failed, partial, streak int
	// chars is the input a dry run's calls would send.
	chars  int
	cancel context.CancelFunc
	// done of total sessions are finished; progress, when set, hears each
	// one, outside mu.
	done, total int
	progress    func(done, total int)
	// report hears each session's event, under mu.
	report func(Event)
	// window decides which loaded sessions map; its undated count is
	// guarded by mu.
	window *sessionWindow
	// failures are the sessions earlier passes failed to map; failedNow
	// and mappedNow are this pass's, by label, and held the sessions
	// skipped for failing too often.
	failures  Failures
	failedNow map[string]SessionFailure
	mappedNow map[string]bool
	// calledNow: a session's model call succeeded this pass.
	calledNow bool
	// inWindow are the labels the pass found before any limit, and outNow
	// the ones it read and found outside the window.
	inWindow, outNow map[string]bool
	held             int
}

func (r *mapRun) emit(ev Event) {
	if r.report != nil {
		r.report(ev)
	}
}

// InWindow reports whether any of a session's events fall at or after
// cutoff, an RFC 3339 time; both are compared as instants, whatever their
// offset or fractional seconds, and "" is no cutoff.
func InWindow(evs []events.Event, cutoff string) bool {
	if cutoff == "" {
		return len(evs) > 0
	}
	c, cerr := time.Parse(time.RFC3339Nano, cutoff)
	for _, e := range evs {
		if t, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil && cerr == nil {
			if !t.Before(c) {
				return true
			}
		} else if e.Timestamp != "" && e.Timestamp >= cutoff {
			return true
		}
	}
	return false
}

// datedEvents reports whether any of a session's events carries a
// timestamp; a session with none can't be placed in a bounded window.
func datedEvents(evs []events.Event) bool {
	for _, e := range evs {
		if e.Timestamp != "" {
			return true
		}
	}
	return false
}

// takeSession says whether the map reads a session. One in the window is
// read. One whose events carry no timestamps falls out of every window,
// even --since all, if judged by timestamp alone; so an unbounded window
// (all) takes it, and it maps as undated, while a bounded window skips and
// counts it for the caller's one warning.
func takeSession(evs []events.Event, cutoff string, all bool, undatedSkipped *int) bool {
	if InWindow(evs, cutoff) {
		return true
	}
	if datedEvents(evs) {
		return false
	}
	if all {
		return true
	}
	*undatedSkipped++
	return false
}

func newJob(m *learn.Mapper, harnessName, session, name string, load func() ([]events.Event, error)) mapJob {
	return mapJob{m: m, harness: harnessName, session: session, load: load, name: name,
		label: harnessName + "/" + session + " @" + m.Host}
}

// archived is a load for events already read from an archive.
func archived(evs []events.Event) func() ([]events.Event, error) {
	return func() ([]events.Event, error) { return evs, nil }
}

// read says whether the map reads a job's loaded events: a load error is
// reported and counted as skipped, and a session with no event in the
// window is dropped uncounted. Called under mu.
func (r *mapRun) read(j mapJob, evs []events.Event, err error) bool {
	if err != nil {
		r.emit(SessionSkipped{Name: j.name, Err: err})
		r.skipped++
		return false
	}
	return takeSession(evs, r.window.cutoff, r.window.all, &r.window.undated)
}

// dryRun reports what mapping the job would do, without a model call.
func (r *mapRun) dryRun(ctx context.Context, j mapJob) {
	evs, err := j.load()
	if !r.read(j, evs, err) {
		return
	}
	observe, judge, chars, err := j.m.WouldSend(ctx, j.harness, j.session, evs)
	r.chars += chars
	switch {
	case err != nil:
		r.emit(SessionSkipped{Name: j.label, Err: err})
		r.skipped++
	case observe:
		r.emit(WouldObserve{Label: j.label, Events: len(evs)})
		r.mapped++
	case judge:
		r.emit(WouldJudge{Label: j.label, Events: len(evs)})
		r.judged++
	default:
		r.cached++
	}
}

// work reads and maps one job and records the result.
func (r *mapRun) work(ctx context.Context, j mapJob) {
	evs, err := j.load()
	r.mu.Lock()
	take := r.read(j, evs, err)
	if !take && err == nil && r.outNow != nil {
		r.outNow[j.label] = true
	}
	mark := ""
	if take {
		mark = contentMark(evs)
		if f, ok := r.failures[j.label]; ok && f.Content == mark && f.Held() {
			r.emit(SessionHeld{Label: j.label, Tries: f.Tries, Err: f.Err})
			r.held++
			take = false
		}
	}
	r.mu.Unlock()
	var res *learn.Mapped
	if take {
		res, err = j.m.MapSession(ctx, j.harness, j.session, evs)
	}
	r.mu.Lock()
	r.done++
	done := r.done
	if take {
		r.record(ctx, j, mark, res, err)
	}
	r.mu.Unlock()
	if r.progress != nil && ctx.Err() == nil {
		r.progress(done, r.total)
	}
}

// record counts and reports one mapped session. Called under mu.
func (r *mapRun) record(ctx context.Context, j mapJob, mark string, res *learn.Mapped, err error) {
	if err != nil {
		if ctx.Err() != nil {
			return // stopped on purpose; not this session's failure
		}
		if r.failedNow != nil {
			r.failedNow[j.label] = SessionFailure{Content: mark, Err: err.Error()}
		}
		// One session the model can't read doesn't stop the rest; it isn't
		// cached, so the next run retries it. A run of failures in a row
		// looks like auth or an outage, so stop rather than spend on it.
		r.emit(SessionFailed{Err: err}) // names the session
		r.failed++
		r.streak++
		if r.streak == maxFailStreak {
			r.emit(FailStreak{N: r.streak})
			r.cancel()
		}
		return
	}
	r.streak = 0
	if r.mappedNow != nil {
		r.mappedNow[j.label] = true
	}
	r.calledNow = r.calledNow || res.Observed || res.Judged
	hits := 0
	if res.Hits != nil {
		hits = len(res.Hits.Hits)
	}
	switch {
	case res.Observed:
		r.mapped++
		if res.Observations.Partial != nil {
			r.partial++
		}
		r.emit(SessionObserved{Done: r.done, Total: r.total, Label: j.label, Observations: len(res.Observations.Observations),
			Hits: hits, Usage: res.Usage, Partial: res.Observations.Partial})
	case res.Judged:
		r.judged++
		r.emit(SessionJudged{Done: r.done, Total: r.total, Label: j.label, Hits: hits, Usage: res.Usage})
	default:
		r.cached++
	}
}

// runAll maps the jobs with workers running at once, in order, until done
// or stopped by a failure streak.
func (r *mapRun) runAll(ctx context.Context, jobs []mapJob, workers int) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.cancel = cancel
	ch := make(chan mapJob)
	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				if ctx.Err() != nil {
					continue // stopped; start no more sessions
				}
				r.work(ctx, j)
			}
		}()
	}
feed:
	for _, j := range jobs {
		select {
		case ch <- j:
		case <-ctx.Done():
			break feed
		}
	}
	close(ch)
	wg.Wait()
}

// ObservePass is one observe pass, planned: the sessions it would read and
// what it reads beside them, before any model call.
type ObservePass struct {
	env          *Env
	st           store.Store
	pending      *store.Pending
	repos        []learn.Repo
	run          *mapRun
	mappers      []*learn.Mapper
	jobs         []mapJob
	notes        []harness.Memory
	noteHarness  map[string]string
	cutoffTime   time.Time
	fromArchives bool
}

// PlanObserve lists the sessions a pass over o.Since would read, calling
// no model.
func PlanObserve(ctx context.Context, env *Env, o ObserveOptions) (*ObservePass, error) {
	l := env.Settings.Learn
	if err := model.Check(o.Runner, model.Call{Model: l.ObserveModel, Effort: l.ObserveEffort}); err != nil {
		return nil, fmt.Errorf("learn.observe_effort: %w", err)
	}
	w := sessionWindow{cutoff: o.Since.UTC().Format("2006-01-02T15:04:05Z"), all: o.Since.IsZero(), idle: o.Idle}
	open := o.Open
	if open == nil {
		open = func() (store.Store, *store.Pending, *learn.Ledger, error) {
			st, pending, err := ObserveStore(ctx, env)
			if err != nil {
				return nil, nil, nil, err
			}
			// The store's ledger first, so the rule ids this host shows the model
			// are the reducer's, whichever host this is. A map only shows rules, so
			// a failure folding other hosts' reviews degrades to a warning.
			ledger, err := ObserveLedger(ctx, env, st, pending)
			return st, pending, ledger, err
		}
	}
	st, pending, ledger, err := open()
	if err != nil {
		return nil, err
	}
	repos, err := Repos(ctx, env)
	if err != nil {
		return nil, err
	}
	p := &ObservePass{env: env, st: st, pending: pending, repos: repos, run: &mapRun{window: &w}, cutoffTime: o.Since,
		fromArchives: o.Archives, noteHarness: map[string]string{}}
	// A rule a ledger written before repos were named by origin gets its
	// repo here, where the target maps to a checkout.
	learn.TagRepos(ledger.Rules, repos, env.Home)
	// Each enabled harness's files, includes followed, as the gates read them.
	readers := map[string][]string{}
	linter := &lint.Linter{Home: env.Home}
	for _, h := range env.Harnesses {
		readers[h.Name()] = linter.Reach(h.ContextFiles())
	}
	mapper := p.mapperFor(o.Runner, ledger, &learn.Scoping{Repos: repos, Home: env.Home, Readers: readers})
	for _, h := range env.Harnesses {
		onDisk, err := p.diskJobs(h, mapper(env.Settings.Host, h), &w)
		if err != nil {
			return nil, err
		}
		if o.Archives {
			err := p.archiveJobs(ctx, h, w.cutoff, func(host string) *learn.Mapper { return mapper(host, h) }, onDisk, &w.undated)
			if err != nil {
				return nil, err
			}
		}
	}
	failures, err := LoadFailures(env.Home)
	if err != nil {
		env.emit(FailuresUnread{Err: err})
		failures = Failures{}
	}
	p.run.failures = failures
	p.run.inWindow = map[string]bool{}
	for _, j := range p.jobs {
		p.run.inWindow[j.label] = true
	}
	// Sessions that failed before go last, so they never stop a pass
	// before the sessions behind them.
	sort.SliceStable(p.jobs, func(i, j int) bool {
		_, fi := failures[p.jobs[i].label]
		_, fj := failures[p.jobs[j].label]
		return !fi && fj
	})
	if o.Limit > 0 && len(p.jobs) > o.Limit {
		p.jobs = p.jobs[:o.Limit]
	}
	if err := p.readNotes(); err != nil {
		return nil, err
	}
	return p, nil
}

// sessionWindow is which sessions a map reads: from cutoff, or all, and
// none active within idle; undated counts those skipped for no timestamps.
type sessionWindow struct {
	cutoff  string
	all     bool
	idle    time.Duration
	undated int
}

// PlannedSession is one session a pass would read; init's survey tallies them.
type PlannedSession struct {
	Harness, Session string
	Events           []events.Event
	Mapper           *learn.Mapper
}

// Each calls fn with every session in the pass, in job order, reading
// each one in turn; like Calls, it reports and counts nothing.
func (p *ObservePass) Each(fn func(PlannedSession)) {
	w := p.run.window
	for _, j := range p.jobs {
		evs, err := j.load()
		if err == nil && takeSession(evs, w.cutoff, w.all, new(int)) {
			fn(PlannedSession{Harness: j.harness, Session: j.session, Events: evs, Mapper: j.m})
		}
	}
}

// emitUndated reports, once, the sessions a bounded window skipped for
// having no timestamps.
func (p *ObservePass) emitUndated() {
	if w := p.run.window; w.undated > 0 {
		p.env.emit(UndatedSkipped{N: w.undated})
		w.undated = 0
	}
}

// mapperFor makes the pass's mapper for one host's sessions of a harness.
func (p *ObservePass) mapperFor(runner model.Runner, ledger *learn.Ledger, scoping *learn.Scoping) func(host string, h harness.Harness) *learn.Mapper {
	env := p.env
	return func(host string, h harness.Harness) *learn.Mapper {
		m := &learn.Mapper{
			Store: p.st, Runner: runner, Model: env.Settings.Learn.ObserveModel, Effort: env.Settings.Learn.ObserveEffort,
			Host: host, Rules: ledger.Rules, Clock: env.Clock, Out: env.Out, Scoping: scoping,
			Redact: env.Settings.Archive.Redact,
		}
		if host == env.Settings.Host && env.Settings.Harnesses[h.Name()].Format != config.FormatEvents {
			// Only this machine's own sessions name paths that exist here;
			// an events harness's ran elsewhere.
			m.Home, m.Locate = env.Home, learn.LocateCheckout(env.Home, GitDirs(env.Settings))
		}
		p.mappers = append(p.mappers, m)
		return m
	}
}

// diskJobs adds a job for each of h's sessions on disk in w, newest
// first, and returns their session ids.
func (p *ObservePass) diskJobs(h harness.Harness, m *learn.Mapper, w *sessionWindow) (map[string]bool, error) {
	env := p.env
	sessions, err := h.Sessions()
	if err != nil {
		return nil, err
	}
	// Sessions still on disk read from disk; the archives fill in only
	// this host's sessions that are gone (dedupe by session id).
	onDisk := map[string]bool{}
	for _, s := range sessions {
		if id, ok := h.SessionID(s.Path); ok {
			onDisk[id] = true
		}
	}
	sessions = onePerSession(h, sessions)
	// Newest first, so --limit spends the budget on recent sessions.
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].ModTime.After(sessions[j].ModTime) })
	now := env.Clock.Now()
	for _, s := range sessions {
		if w.idle > 0 && now.Sub(s.ModTime) < w.idle {
			continue // still going, or just ended and may be picked up again
		}
		if !w.all && s.ModTime.Before(p.cutoffTime.Truncate(time.Second)) {
			continue // unchanged since before the window
		}
		session, _ := h.SessionID(s.Path)
		path, host := s.Path, env.Settings.Host
		p.jobs = append(p.jobs, newJob(m, h.Name(), session, path, func() ([]events.Event, error) {
			return h.ReadSessionFile(path, host)
		}))
	}
	return onDisk, nil
}

// onePerSession keeps one transcript per session id: the newest, and of
// two as new, the larger. A harness can hold a session at two paths, such
// as a copy it keeps beside another session, and both would map under one
// id.
func onePerSession(h harness.Harness, sessions []harness.SessionFile) []harness.SessionFile {
	at := map[string]int{}
	out := make([]harness.SessionFile, 0, len(sessions))
	for _, s := range sessions {
		id, ok := h.SessionID(s.Path)
		i, seen := at[id]
		switch {
		case !ok || !seen:
			if ok {
				at[id] = len(out)
			}
			out = append(out, s)
		case s.Size == 0:
			// An empty copy never wins.
		case out[i].Size == 0, s.ModTime.After(out[i].ModTime), s.ModTime.Equal(out[i].ModTime) && s.Size > out[i].Size:
			out[i] = s
		}
	}
	return out
}

// readNotes reads each harness's own memory notes, which are evidence
// too and call no model.
func (p *ObservePass) readNotes() error {
	for _, h := range p.env.Harnesses {
		mems, err := h.Memories()
		if err != nil {
			return err
		}
		for _, m := range mems {
			p.noteHarness[m.Path] = h.Name()
		}
		p.notes = append(p.notes, mems...)
	}
	return nil
}

// Calls counts the model calls the pass would make: sessions to observe,
// and sessions already observed that only need judging against rules, and
// the input they would send.
func (p *ObservePass) Calls(ctx context.Context) (observe, judge, chars int) {
	for _, j := range p.jobs {
		evs, err := j.load()
		if err != nil || !takeSession(evs, p.run.window.cutoff, p.run.window.all, new(int)) {
			continue
		}
		o, jd, n, err := j.m.WouldSend(ctx, j.harness, j.session, evs)
		chars += n
		switch {
		case err != nil:
		case o:
			observe++
		case jd:
			judge++
		}
	}
	return observe, judge, chars
}

// DryRun reports what the pass would do; the caller prices it.
func (p *ObservePass) DryRun(ctx context.Context) ObserveResult {
	env, run := p.env, p.run
	run.report = env.emit
	for _, j := range p.jobs {
		run.dryRun(ctx, j)
	}
	p.emitUndated()
	if len(p.notes) > 0 {
		env.emit(DryRunNotes{N: len(p.notes)})
	}
	if srcs := env.Settings.Learn.Evidence; len(srcs) > 0 {
		env.emit(DryRunEvidence{Sources: srcs})
	}
	env.emit(DryRunTotals{Observed: run.mapped, Judged: run.judged, Cached: run.cached})
	return p.result()
}

// Execute runs the pass. progress, when set, is called after each session
// with how many of the pass's sessions are done. The error is what stopped
// the pass; sessions that failed are counted in Failed instead.
func (p *ObservePass) Execute(ctx context.Context, progress func(done, total int)) (ObserveResult, error) {
	env, st, run := p.env, p.st, p.run
	run.total, run.progress, run.report = len(p.jobs), progress, env.emit
	run.failedNow, run.mappedNow, run.outNow = map[string]SessionFailure{}, map[string]bool{}, map[string]bool{}
	run.runAll(ctx, p.jobs, env.Settings.Learn.ObserveWorkers)
	p.emitUndated()
	if err := p.saveFailures(); err != nil {
		env.emit(FailuresUnread{Err: err, Write: true})
	}
	if err := p.putNotes(ctx); err != nil {
		return p.result(), err
	}
	if err := p.readEvidence(ctx); err != nil {
		return p.result(), err
	}
	res := p.result()
	env.emit(ObserveTotals{Result: res})
	if !p.fromArchives {
		UnobservedHosts(ctx, env, st)
	}
	if p.pending != nil {
		if err := p.pending.RemoteErr(); err != nil {
			env.emit(StoreDown{Err: err})
		}
		n, err := p.pending.Waiting()
		if err != nil {
			return res, err
		}
		res.Waiting = n
		if n > 0 {
			env.emit(ObjectsWaiting{N: n})
		}
	}
	return res, nil
}

// saveFailures records this pass's failing sessions and forgets the ones
// that mapped or that the window no longer holds.
func (p *ObservePass) saveFailures() error {
	run := p.run
	if run.failures == nil {
		run.failures = Failures{}
	}
	pruned := false
	for label := range run.failures {
		if run.mappedNow[label] || run.outNow[label] || (run.inWindow != nil && !run.inWindow[label]) {
			delete(run.failures, label)
			pruned = true
		}
	}
	if len(run.failedNow) == 0 && !pruned {
		return nil
	}
	now := p.env.Clock.Now().UTC().Format(time.RFC3339)
	for label, f := range run.failedNow {
		prev, ok := run.failures[label]
		if ok && prev.Content == f.Content {
			f.Tries = prev.Tries
		}
		if run.calledNow {
			f.Tries++
		}
		f.At = now
		run.failures[label] = f
	}
	return run.failures.Save(p.env.Home)
}

// result is the pass's counts so far and its model usage.
func (p *ObservePass) result() ObserveResult {
	run := p.run
	res := ObserveResult{Observed: run.mapped, Judged: run.judged, Cached: run.cached, Skipped: run.skipped,
		Failed: run.failed, Held: run.held, Partial: run.partial, Chars: run.chars, Notes: len(p.notes)}
	for _, m := range p.mappers {
		res.Usage = res.Usage.Add(m.Usage)
	}
	return res
}

// putNotes stores each harness's memory notes.
func (p *ObservePass) putNotes(ctx context.Context) error {
	env := p.env
	added := 0
	for _, h := range env.Harnesses {
		var mine []harness.Memory
		for _, m := range p.notes {
			if p.noteHarness[m.Path] == h.Name() {
				mine = append(mine, m)
			}
		}
		n, err := learn.PutMemories(ctx, p.st, mine, h.Name(), env.Settings.Host, env.Home, learn.LocateCheckout(env.Home, GitDirs(env.Settings)), env.Clock.Now())
		if err != nil {
			return err
		}
		added += n
	}
	if len(p.notes) > 0 {
		env.emit(NotesStored{Read: len(p.notes), Changed: added})
	}
	return nil
}

// readEvidence reads and stores evidence from outside the chat: review
// comments and failed checks on agent-authored changes, with no model
// call. A source that can't answer (gh missing, offline) is a warning,
// not a failed map.
func (p *ObservePass) readEvidence(ctx context.Context) error {
	env := p.env
	for _, name := range env.Settings.Learn.Evidence {
		src, err := evidence.Open(name, evidence.Options{Repos: evidenceRepos(p.repos), Trailer: env.Settings.Learn.EvidenceTrailer, Credentials: env.Credentials()})
		if err != nil {
			return err
		}
		// A source may answer partially: items from the repos that worked,
		// plus an error for the ones that didn't. The items still count.
		items, err := src.Items(ctx, p.cutoffTime)
		if err != nil {
			env.emit(EvidenceFailed{Source: name, Err: err})
			if len(items) == 0 {
				continue
			}
		}
		n, err := learn.PutEvidence(ctx, p.st, items, src.Name(), env.Clock.Now())
		if err != nil {
			return err
		}
		env.emit(EvidenceStored{Source: name, Items: len(items), Changed: n})
	}
	return nil
}

// archiveJobs adds jobs for archived sessions in the store, for weeks that
// overlap the window: other hosts' sessions, and this host's own whose
// transcripts are gone from disk (onDisk lists the session ids still there,
// which keep reading from disk). A session archived in more than one week
// is read from its latest week, which holds the whole file. A session
// whose latest week won't parse is named and counted as skipped; the rest
// of its week is read.
func (p *ObservePass) archiveJobs(ctx context.Context, h harness.Harness, cutoff string,
	mapper func(host string) *learn.Mapper, onDisk map[string]bool, undatedSkipped *int) error {
	env, st, cutoffTime := p.env, p.st, p.cutoffTime
	keys, err := st.List(ctx, h.Name()+"/")
	if err != nil {
		return err
	}
	byHost := map[string][]string{}
	var hosts []string
	for _, key := range keys {
		_, host, w, ok := archive.ParseKey(key)
		if !ok {
			continue
		}
		if _, end := w.Span(); end.Before(cutoffTime) {
			continue
		}
		if byHost[host] == nil {
			hosts = append(hosts, host)
		}
		byHost[host] = append(byHost[host], key) // List is sorted: oldest week first
	}
	for _, host := range hosts {
		sessions := map[string][]events.Event{}
		type unread struct {
			key, member string
			err         error
		}
		unreadable := map[string]unread{}
		var order []string
		for _, key := range byHost[host] {
			env.emit(ArchiveReading{Key: key})
			r, err := st.Get(ctx, key)
			if err != nil {
				return err
			}
			bad := map[string]unread{}
			evs, err := harness.ReadTarZstSkipping(h, r, host, func(member string, err error) {
				if s, ok := h.SessionID(member); ok {
					bad[s] = unread{key, member, err}
				}
			})
			r.Close()
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			week := map[string][]events.Event{}
			for _, e := range evs {
				week[e.Session] = append(week[e.Session], e)
			}
			for s, se := range week {
				if _, seen := sessions[s]; !seen {
					order = append(order, s)
				}
				sessions[s] = se
				delete(unreadable, s)
			}
			// An older week's copy is partial, so it never stands in.
			for s, u := range bad {
				if _, seen := sessions[s]; !seen {
					if _, seen := unreadable[s]; !seen {
						order = append(order, s)
					}
				}
				delete(sessions, s)
				unreadable[s] = u
			}
		}
		m := mapper(host)
		for _, s := range order {
			if onDisk[s] {
				continue
			}
			if u, ok := unreadable[s]; ok {
				env.emit(SessionSkipped{Name: u.key + ": " + u.member, Err: u.err})
				p.run.skipped++
				continue
			}
			if takeSession(sessions[s], cutoff, cutoffTime.IsZero(), undatedSkipped) {
				p.jobs = append(p.jobs, newJob(m, h.Name(), s, h.Name()+"/"+s, archived(sessions[s])))
			}
		}
	}
	return nil
}

// unobservedDays is how long a host may archive sessions with no
// observations from it before learn warns.
const unobservedDays = 14

// UnobservedHosts names hosts whose recent archives have no recent
// observations: their sessions reach the archive but never the reduce.
func UnobservedHosts(ctx context.Context, env *Env, st store.Store) {
	byHarness := map[string][]learn.SessionObservations{}
	for _, h := range env.Harnesses {
		obs, err := learn.ListObservations(ctx, st, h.Name())
		if err != nil {
			return
		}
		byHarness[h.Name()] = obs
	}
	unobservedHosts(ctx, env, st, byHarness)
}

// unobservedHosts is UnobservedHosts over each harness's observations, already listed.
func unobservedHosts(ctx context.Context, env *Env, st store.Store, byHarness map[string][]learn.SessionObservations) {
	since := env.Clock.Now().AddDate(0, 0, -unobservedDays)
	for _, h := range env.Harnesses {
		keys, err := st.List(ctx, h.Name()+"/")
		if err != nil {
			return
		}
		archived := map[string]bool{}
		for _, key := range keys {
			if _, host, w, ok := archive.ParseKey(key); ok {
				if _, end := w.Span(); !end.Before(since) {
					archived[host] = true
				}
			}
		}
		for _, so := range byHarness[h.Name()] {
			if t, err := time.Parse(time.RFC3339, so.ObservedAt); err == nil && !t.Before(since) {
				delete(archived, so.Host)
			}
		}
		hosts := make([]string, 0, len(archived))
		for host := range archived {
			hosts = append(hosts, host)
		}
		sort.Strings(hosts)
		for _, host := range hosts {
			env.emit(HostUnobserved{Host: host, Harness: h.Name(), Days: unobservedDays})
		}
	}
}

// maxFailStreak is how many sessions in a row may fail to map before the
// run stops.
const maxFailStreak = 3
