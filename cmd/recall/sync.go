package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/atomicfile"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/imports"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/state"
	"github.com/micahhausler/recall/internal/store"
)

const syncUsage = `Usage:
  recall sync [--force]
        run each step that is due, in order: the configured imports and
        propose on the proposing machine only, then archive and observe on
        every machine. Imports run every sync; archive uploads each finished
        week the store lacks; observe reads sessions quiet for 6 hours and
        uploads its observations; propose runs on each sync, weekly by
        default, and skips a sync within 22 hours of its last run or try.
        --force runs every step whether or not it is due, and observes
        sessions with no quiet period; it still never imports or proposes
        off the proposing machine.
`

// A sync that hasn't finished in workerStale is taken for dead. proposeGap
// spaces propose runs and tries; it is under a day so a daily timer's
// propose isn't skipped when it reaches the step a little sooner.
const (
	workerStale = loop.LockStale
	proposeGap  = 22 * time.Hour
)

// Each sync step's deadline. A step that runs out stops there and the
// next starts with its own, so one slow step never takes another's time.
// The lock is marked fresh as each step starts, and every deadline is
// short of its stale age. Tests shorten them.
var (
	importDeadline  = 20 * time.Minute // each import, or its import.timeout and 5 minutes
	archiveDeadline = 20 * time.Minute
	observeDeadline = 60 * time.Minute
	uploadDeadline  = 15 * time.Minute
	reduceDeadline  = 30 * time.Minute // the rules sync and the reduce
	applyDeadline   = 30 * time.Minute
)

type syncOpts struct {
	force bool
}

// syncStep is one step's result in the sync state file.
type syncStep struct {
	Step   string    `json:"step"`
	Result string    `json:"result"`
	Detail string    `json:"detail,omitempty"`
	Time   time.Time `json:"time"`
}

// syncState is what the last sync did, for `recall status`.
type syncState struct {
	Started time.Time  `json:"started"`
	Steps   []syncStep `json:"steps"`
}

// Step results.
const (
	resultOK      = "ok"
	resultNothing = "nothing due"
	resultNotDue  = "not due"
	resultSkipped = "skipped"
	resultFailed  = "failed"
	resultHeld    = "held" // the rest of the step ran; nothing failed
	resultNotRun  = "not run"
)

func newSyncCmd() *cobra.Command {
	var o syncOpts
	c := &cobra.Command{
		Use:  "sync",
		Long: syncUsage,
		Args: noArgs,
		RunE: func(*cobra.Command, []string) error { return exit(cmdSync(o)) },
	}
	c.Flags().BoolVar(&o.force, "force", false, "run every step whether or not it is due")
	return c
}

func cmdSync(o syncOpts) int {
	env, err := loadArchiveEnv()
	if err != nil {
		return fail(err)
	}
	return runSync(context.Background(), env, o, execSource)
}

// syncRun collects each step's result.
type syncRun struct {
	env   *archiveEnv
	state syncState
	lock  string
}

// step starts a step: it marks the lock fresh and bounds ctx by d.
func (s *syncRun) step(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	state.Beat(s.lock, s.env.clk.Now())
	return context.WithTimeout(ctx, d)
}

func (s *syncRun) record(step, result, detail string) {
	s.state.Steps = append(s.state.Steps, syncStep{Step: step, Result: result, Detail: detail, Time: s.env.clk.Now()})
}

func (s *syncRun) failed() bool {
	for _, st := range s.state.Steps {
		if st.Result == resultFailed {
			return true
		}
	}
	return false
}

// runSync runs each due step under the state lock; a failed step
// is reported and the later steps still run.
func runSync(ctx context.Context, env *archiveEnv, o syncOpts,
	newSource func(name string, imp *config.ImportSettings) imports.Source) int {
	now := env.clk.Now()
	lock := loop.LockPath(env.home)
	release, ok := state.Lock(lock, workerStale, now)
	if !ok {
		fmt.Fprintf(os.Stderr, "recall: sync: another recall run holds %s; nothing ran\n", tilde(lock, env.home))
		return 1
	}
	defer release()
	env = env.holding()
	s := &syncRun{env: env, state: syncState{Started: now}, lock: lock}

	s.imports(ctx, newSource)
	sctx, cancel := s.step(ctx, archiveDeadline)
	s.archive(sctx)
	cancel()
	runner, rerr := env.newRunner()
	if rerr != nil {
		fmt.Fprintf(os.Stderr, "recall: observe: %v\n", rerr)
		s.record("observe", resultFailed, rerr.Error())
	} else {
		sctx, cancel = s.step(ctx, observeDeadline)
		s.observe(sctx, runner, o.force)
		cancel()
	}
	sctx, cancel = s.step(ctx, uploadDeadline)
	s.upload(sctx)
	cancel()
	if rerr != nil {
		fmt.Printf("propose: not run; %v\n", rerr)
		s.record("propose", resultNotRun, rerr.Error())
	} else {
		res, detail := proposeStepWithin(ctx, env, runner, o.force, func() { state.Beat(lock, env.clk.Now()) })
		s.record("propose", res, detail)
	}
	if err := saveSyncState(config.SyncStatePath(env.home), s.state); err != nil {
		fmt.Fprintf(os.Stderr, "recall: sync: %v\n", err)
	}
	if s.failed() {
		return 1
	}
	return 0
}

// claimSkip says why this machine doesn't import or propose, or "" when
// it holds the claim.
func claimSkip(env *archiveEnv, claim string, err error, what string) string {
	switch {
	case err != nil:
		return fmt.Sprintf("couldn't read which machine proposes for this store (%v)", firstLine(err))
	case claim == "":
		return "no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine"
	case claim != env.settings.Host:
		return fmt.Sprintf("%s %s", claim, what)
	}
	return ""
}

func firstLine(err error) string { return strings.SplitN(errText(err), "\n", 2)[0] }

func (s *syncRun) imports(ctx context.Context, newSource func(name string, imp *config.ImportSettings) imports.Source) {
	names := importNames(s.env)
	if len(names) == 0 {
		fmt.Println("import: none configured")
		return
	}
	cctx, cancel := s.step(ctx, importDeadline)
	claim, claimErr := storeClaim(cctx, s.env)
	cancel()
	why := claimSkip(s.env, claim, claimErr, "proposes for this store and runs its imports")
	for _, name := range names {
		step := "import " + name
		if why != "" {
			fmt.Printf("%s: skipped; %s\n", step, why)
			s.record(step, resultSkipped, why)
			continue
		}
		d := max(importDeadline, s.env.settings.Harnesses[name].Import.Timeout+5*time.Minute)
		ictx, cancel := s.step(ctx, min(d, workerStale-10*time.Minute))
		res, err := runImport(ictx, s.env, name, importFlags{}, newSource)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "recall: import %s: %v\n", name, err)
			s.record(step, resultFailed, firstLine(err))
			continue
		}
		if n := len(res.Held); n > 0 {
			// since stays put until --replace.
			s.record(step, resultHeld, fmt.Sprintf("%d session(s) held as shorter than the stored copy; `recall import %s --replace` accepts them", n, name))
			continue
		}
		s.record(step, resultOK, "")
	}
}

func (s *syncRun) archive(ctx context.Context) {
	st, dest, err := openStore(ctx, s.env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: archive: %v\n", err)
		s.record("archive", resultFailed, firstLine(err))
		return
	}
	r := newArchiveRunner(s.env)
	r.Store, r.Dest, r.Quiet = st, dest, true
	r.Out = prefixWriter{"archive: "}
	failed, err := r.Run(ctx, archive.DefaultLookback, false, false)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "recall: archive: %v\n", err)
		s.record("archive", resultFailed, firstLine(err))
	case failed > 0:
		s.record("archive", resultFailed, fmt.Sprintf("%d upload(s) failed", failed))
	case r.Uploaded == 0:
		fmt.Println("archive: nothing due; the store holds every finished week with sessions")
		s.record("archive", resultNothing, "")
	default:
		s.record("archive", resultOK, fmt.Sprintf("%d week(s) uploaded", r.Uploaded))
	}
}

// prefixWriter prints each line it gets with a prefix.
type prefixWriter struct{ prefix string }

func (p prefixWriter) Write(b []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		fmt.Println(p.prefix + l)
	}
	return len(b), nil
}

func (s *syncRun) observe(ctx context.Context, runner model.Runner, force bool) {
	idle := mapIdle
	if force {
		idle = 0
	}
	// sync uploads next; no waiting note
	env := s.env.loop()
	env.Report = func(ev loop.Event) {
		if _, ok := ev.(loop.ObjectsWaiting); !ok {
			printEvent(os.Stdout, os.Stderr, s.env.home, ev)
		}
	}
	cutoff, err := parseSince(fmt.Sprintf("%dd", mapWindowDays), s.env.clk.Now())
	var p *loop.ObservePass
	if err == nil {
		p, err = loop.PlanObserve(ctx, env, loop.ObserveOptions{Runner: runner, Since: cutoff, Idle: idle})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: observe: %v\n", err)
		s.record("observe", resultFailed, firstLine(err))
		return
	}
	res, err := p.Execute(ctx, nil)
	if err != nil {
		fail(err)
	}
	detail := fmt.Sprintf("%d observed, %d cached", res.Observed, res.Cached)
	switch {
	case err != nil || res.Failed > 0:
		s.record("observe", resultFailed, detail)
	case res.Observed+res.Judged == 0:
		s.record("observe", resultNothing, detail)
	default:
		s.record("observe", resultOK, detail)
	}
}

func (s *syncRun) upload(ctx context.Context) {
	if s.env.settings.Store.Kind == "fs" {
		return // observe wrote to the store
	}
	n, err := uploadObservations(ctx, s.env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall: upload: %v\n", err)
		s.record("upload", resultFailed, firstLine(err))
		return
	}
	if n == 0 {
		fmt.Println("upload: nothing waits")
		s.record("upload", resultNothing, "")
		return
	}
	fmt.Printf("upload: %d %s to the store\n", n, plural(n, "object", "objects"))
	s.record("upload", resultOK, fmt.Sprintf("%d uploaded", n))
}

// uploadObservations copies this machine's waiting observations to the
// store; on an fs store observe wrote there directly.
func uploadObservations(ctx context.Context, env *archiveEnv) (int, error) {
	if env.settings.Store.Kind == "fs" {
		return 0, nil
	}
	st, _, err := openStore(ctx, env)
	if err != nil {
		return 0, err
	}
	p, err := store.NewPending(config.PendingDir(env.home), config.UploadedDir(env.home), st)
	if err != nil {
		return 0, err
	}
	return p.Upload(ctx, os.Stderr)
}

// proposeStep proposes on the proposing machine at most once per
// proposeGap, through two stamps: hook-learn.stamp marks a settled run, and
// hook-learn-tried.stamp marks a try. force skips both, never the claim.
// A run that held proposals no git checkout could take isn't settled.
func proposeStep(ctx context.Context, env *archiveEnv, runner model.Runner, force bool) (result, detail string) {
	return proposeStepWithin(ctx, env, runner, force, nil)
}

// proposeStepWithin is proposeStep with each part under its own sync
// deadline; beat, when set, hears each part start.
func proposeStepWithin(ctx context.Context, env *archiveEnv, runner model.Runner, force bool, beat func()) (result, detail string) {
	say := func(result, detail string) (string, string) {
		fmt.Printf("propose: %s; %s\n", result, scrubOut(detail))
		return result, detail
	}
	if beat != nil {
		beat()
	}
	cctx, cancel := context.WithTimeout(ctx, uploadDeadline)
	claim, err := storeClaim(cctx, env)
	cancel()
	if why := claimSkip(env, claim, err, "is the proposing machine for this store"); why != "" {
		return say(resultSkipped, why)
	}
	dir := hookStateDir(env)
	done, tried := filepath.Join(dir, "hook-learn.stamp"), filepath.Join(dir, "hook-learn-tried.stamp")
	now := env.clk.Now()
	if !force {
		if !state.Due(done, proposeGap, now) {
			return say(resultNotDue, "proposals last ran "+stampTime(done)+"; a sync within 22 hours of that skips them")
		}
		if !state.Due(tried, proposeGap, now) {
			return say(resultNotDue, "proposals were last tried "+stampTime(tried)+"; a sync within 22 hours of that skips them")
		}
	}
	if err := loop.Waiting(env.loop()); err != nil {
		return say(resultNotRun, err.Error())
	}
	// no time left is no try
	if err := ctx.Err(); err != nil {
		return say(resultNotRun, "the sync stopped before proposals; the next sync tries again")
	}
	if err := state.Touch(tried, now); err != nil {
		fmt.Fprintf(os.Stderr, "recall: propose: recording this try: %v; the next sync may try again before 22 hours pass\n", err)
	}
	o := loop.ReduceOptions{Runner: runner}
	if beat != nil {
		o.ReduceDeadline, o.ApplyDeadline = reduceDeadline, applyDeadline
		o.Beat = beat
	}
	res, err := loop.Run(ctx, env.loop(), o)
	if err != nil {
		failStep(env, err)
		fmt.Println("propose: failed; the next sync 22 hours or more from now tries again")
		return resultFailed, firstLine(err)
	}
	if res.Unplaced.Proposals > 0 {
		fmt.Println("propose: held; the next sync 22 hours or more from now tries again")
		return resultHeld, unplacedText(res.Unplaced, env.home)
	}
	if res.Done {
		if err := state.Touch(done, now); err != nil {
			fmt.Fprintf(os.Stderr, "recall: propose: recording this run: %v; the next sync proposes again\n", err)
		}
	}
	return resultOK, ""
}

func stampTime(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "never"
	}
	return st.ModTime().Format("2006-01-02 15:04")
}

func saveSyncState(path string, s syncState) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o644)
}

// loadSyncState reads the last sync's results; ok is false before any.
func loadSyncState(path string) (s syncState, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &s) != nil {
		return syncState{}, false
	}
	return s, true
}
