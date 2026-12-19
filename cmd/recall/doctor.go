package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/store/s3setup"
	"github.com/micahhausler/recall/internal/wrap"
	"github.com/spf13/cobra"
)

const doctorUsage = `Usage:
  recall config doctor [--yes] [--dry-run]

Checks each setting against this machine and the store, says what is
broken and why, and prints the fix. It asks before it changes anything,
and never edits a context file or moves the proposing machine.

  --yes       apply each fix without asking
  --dry-run   print the findings and fixes; change nothing
`

// waitTooLong is how long an observation may wait to upload before doctor
// reports it.
const waitTooLong = 8 * 24 * time.Hour

type doctorOpts struct {
	yes, dryRun bool
}

// doctorDeps are what doctor reads and runs; tests swap them.
type doctorDeps struct {
	home, base, hostname, goos string
	scheduler, self, gh        string
	// sysRoot is where the system's files are, "/"; "" skips the checks
	// that read them.
	sysRoot  string
	clk      clock.Clock
	lookPath func(string) (string, error)
	newEnv   func(*config.Settings) (*archiveEnv, error)
	// openStore returns nil, nil for a store that doesn't exist yet.
	openStore func(context.Context, *archiveEnv) (store.Store, error)
	// ask is nil with no terminal.
	ask *prompt.Prompter
}

// finding is one problem, its fix, and how doctor applies it; apply nil
// is a fix for the owner to make.
type finding struct {
	problem string
	detail  []string
	fix     string
	apply   func() error
	ask     string
	def     bool
	// onYes: --yes applies it.
	onYes bool
}

func newDoctorCmd() *cobra.Command {
	var o doctorOpts
	c := &cobra.Command{
		Use:  "doctor",
		Long: doctorUsage,
		Args: noArgs,
		RunE: func(*cobra.Command, []string) error { return exit(cmdConfigDoctor(o)) },
	}
	c.Flags().BoolVar(&o.yes, "yes", false, "apply each fix without asking")
	c.Flags().BoolVar(&o.dryRun, "dry-run", false, "print the findings and fixes; change nothing")
	return c
}

func cmdConfigDoctor(o doctorOpts) int {
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	home = filepath.Clean(home)
	self, err := selfPath()
	if err != nil {
		return fail(err)
	}
	hostname, _ := os.Hostname()
	d := doctorDeps{
		home: home, base: config.DefaultBase(home), hostname: shortHost(hostname), goos: runtime.GOOS,
		scheduler: recur.ForOS(), self: self, gh: initGH, clk: clock.Real{}, lookPath: exec.LookPath, sysRoot: cronRoot,
		newEnv: func(s *config.Settings) (*archiveEnv, error) {
			hs, err := adapters.Enabled(s)
			if err != nil {
				return nil, err
			}
			return &archiveEnv{home: home, settings: s, harnesses: hs, clk: clock.Real{}}, nil
		},
		openStore: func(ctx context.Context, env *archiveEnv) (store.Store, error) {
			return initStore(ctx, env, true)
		},
	}
	if initTerminal() {
		d.ask = prompt.New(initStdin, os.Stdout, initRaw)
		d.ask.Width = stdoutWidth
	}
	return runDoctor(context.Background(), os.Stdout, d, o)
}

// runDoctor checks, reports, and fixes; every check is a finding, never
// a stop, except a config that doesn't load and an interrupted question.
func runDoctor(ctx context.Context, w io.Writer, d doctorDeps, o doctorOpts) int {
	out := wrapOut(w)
	defer out.Flush()
	r := &doctorRun{w: out, d: d, o: o}
	c, err := config.Load(d.base)
	if err != nil {
		return r.report([]finding{{problem: "the config doesn't load: " + scrubStatus(errText(err), d.home), fix: "fix the file and line it names, then run `recall config doctor` again"}})
	}

	err = r.keys()
	if r.stop != nil {
		return r.stopped()
	}
	if err == nil {
		c, err = config.Load(d.base)
	}
	if err != nil {
		f := finding{problem: "the config doesn't load after a removal: " + scrubStatus(errText(err), d.home), fix: "fix the file and line it names"}
		return r.report([]finding{f})
	}
	settings, err := c.Settings(d.home, d.hostname)
	if err != nil {
		f := finding{problem: "a setting is wrong: " + scrubStatus(errText(err), d.home), fix: "fix the file and line it names, then run `recall config doctor` again"}
		return r.report([]finding{f})
	}
	env, err := d.newEnv(settings)
	if err != nil {
		f := finding{problem: "an agent doesn't open: " + scrubStatus(errText(err), d.home), fix: "fix its harness.* settings, then run `recall config doctor` again"}
		return r.report([]finding{f})
	}
	var fs []finding
	fs = append(fs, r.writeCheck(ctx, env)...)
	if r.stop != nil {
		return r.stopped()
	}
	fs = append(fs, doctorTimer(env, d, o.yes)...)
	fs = append(fs, doctorCronTZ(env, d)...)
	fs = append(fs, doctorHostAndStore(ctx, c, env, d)...)
	fs = append(fs, doctorUpload(env)...)
	fs = append(fs, doctorWaiting(env, d)...)
	fs = append(fs, doctorGH(ctx, env, d)...)
	fs = append(fs, doctorRunner(env, d)...)
	fs = append(fs, doctorGitDirs(ctx, env)...)
	fs = append(fs, doctorContexts(ctx, env)...)
	return r.report(fs)
}

// doctorRun is one run's counts and whether a question stopped it.
type doctorRun struct {
	w *wrap.Writer
	d doctorDeps
	o doctorOpts
	// fixed and left count findings; askable are left ones a terminal could
	// apply, and byYes the ones --yes would.
	fixed, left, askable, byYes int
	stop                        error
}

// report prints each finding and applies the fixes it may.
func (r *doctorRun) report(fs []finding) int {
	for _, f := range fs {
		printFinding(r.w, f)
		r.applyFix(f)
		if r.stop != nil {
			return r.stopped()
		}
	}
	return r.summary()
}

func printFinding(w io.Writer, f finding) {
	fmt.Fprintf(w, "- %s\n", f.problem)
	for _, l := range f.detail {
		fmt.Fprintf(w, "  %s\n", l)
	}
	fmt.Fprintf(w, "  fix: %s\n", f.fix)
}

// applyFix asks, or takes --yes, applies f, and counts it; a failed
// question sets r.stop.
func (r *doctorRun) applyFix(f finding) bool {
	ok := r.tryFix(f)
	switch {
	case ok:
		r.fixed++
	case r.stop == nil:
		r.left++
		if f.apply != nil {
			r.askable++
			if f.onYes {
				r.byYes++
			}
		}
	}
	return ok
}

func (r *doctorRun) tryFix(f finding) bool {
	if f.apply == nil || r.o.dryRun {
		return false
	}
	switch {
	case r.o.yes && !f.onYes:
		fmt.Fprintln(r.w, "  left alone: --yes never removes a key recall has never heard of")
		return false
	case r.o.yes:
	case r.d.ask == nil:
		return false
	default:
		_ = r.w.Flush()
		yes, err := r.d.ask.Confirm("  "+f.ask, f.def)
		if err != nil {
			r.stop = err
			fmt.Fprintln(r.w)
			return false
		}
		if !yes {
			return false
		}
	}
	if err := f.apply(); err != nil {
		fmt.Fprintf(r.w, "  failed: %s\n", scrubStatus(errText(err), r.d.home))
		return false
	}
	fmt.Fprintln(r.w, "  fixed")
	return true
}

// stopped ends a run a question was interrupted in: 130 for Ctrl-C, 1
// for the end of input.
func (r *doctorRun) stopped() int {
	fmt.Fprintf(r.w, "recall config doctor: stopped; %d fixed, nothing more changed\n", r.fixed)
	if errors.Is(r.stop, prompt.ErrInterrupt) {
		return 130
	}
	return 1
}

func (r *doctorRun) summary() int {
	w, fixed, left := r.w, r.fixed, r.left
	switch {
	case fixed == 0 && left == 0:
		fmt.Fprintln(w, "recall config doctor: nothing to fix")
		return 0
	case left == 0:
		fmt.Fprintf(w, "recall config doctor: fixed %d %s\n", fixed, plural(fixed, "problem", "problems"))
		return 0
	}
	fmt.Fprintf(w, "recall config doctor: %d %s left", left, plural(left, "problem", "problems"))
	if fixed > 0 {
		fmt.Fprintf(w, ", %d fixed", fixed)
	}
	switch {
	case r.o.dryRun:
		fmt.Fprint(w, "; --dry-run changed nothing")
	case !r.o.yes && r.d.ask == nil && r.askable > 0:
		fmt.Fprint(w, "; run `recall config doctor` in a terminal to apply the fixes it can")
		if r.byYes > 0 {
			fmt.Fprint(w, ", or pass --yes")
		}
	}
	fmt.Fprintln(w)
	return 1
}

// keys offers to remove each key the schema doesn't know, one at a time,
// reloading after each removal so lines and shadowed keys stay right.
func (r *doctorRun) keys() error {
	t := func(p string) string { return tilde(p, r.d.home) }
	seen := map[string]bool{}
	id := func(wn config.Warning) string { return wn.Origin.File + "\x00" + wn.Key }
	for {
		c, err := config.Load(r.d.base)
		if err != nil {
			return err
		}
		var next *config.Warning
		for _, wn := range c.Warnings() {
			if !seen[id(wn)] {
				seen[id(wn)] = true
				next = &wn
				break
			}
		}
		if next == nil {
			return nil
		}
		wn := *next
		file := wn.Origin.File
		what := "key"
		if wn.Table() {
			what = "table"
		}
		f := finding{onYes: wn.Removed(), def: wn.Removed()}
		if wn.Removed() {
			f.problem = fmt.Sprintf("%s: %q is a %s recall removed in v%s", t(wn.Origin.String()), wn.Key, what, wn.Since)
			f.detail = []string{wn.Replacement}
		} else {
			f.problem = fmt.Sprintf("%s: recall doesn't know the %s %q", t(wn.Origin.String()), what, wn.Key)
			f.detail = []string{"a newer recall may use this key; removing it here removes it for every machine that shares this file."}
		}
		if err := config.RemovableKey(wn); err != nil {
			f.fix = fmt.Sprintf("delete %q at %s by hand: %s", wn.Key, t(wn.Origin.String()), byHandReason(err))
		} else {
			f.fix = fmt.Sprintf("delete %q from %s", wn.Key, t(file))
			f.ask = fmt.Sprintf("Remove %s from %s?", wn.Key, t(file))
			f.apply = func() error { return config.RemoveKey(wn) }
		}
		if wn.RenamedTo != "" {
			r.renamed(c, wn, &f)
		}
		printFinding(r.w, f)
		if r.applyFix(f) && !wn.Table() {
			r.emptiedTables(wn, seen, id)
		}
		if r.stop != nil {
			return nil
		}
	}
}

// renamed makes f, the finding for a renamed key, keep the value that
// wins by file rank: a move to the new name in recall config set's
// drop-in, a delete when the new name is set in the same file or a later
// one and the old key is in the drop-in or the new name's file, or the
// step to make by hand in any other file.
func (r *doctorRun) renamed(c *config.Config, wn config.Warning, f *finding) {
	t := func(p string) string { return tilde(p, r.d.home) }
	file, to := wn.Origin.File, wn.RenamedTo
	f.problem = fmt.Sprintf("%s: %q is a key recall renamed to %q in v%s", t(wn.Origin.String()), wn.Key, to, wn.Since)
	drop := filepath.Join(filepath.Dir(r.d.base), "config.d", config.SetFile)
	value := formatValue(wn.Value)
	f.detail = []string{fmt.Sprintf("%s = %s, unless it moves to %s", wn.Key, value, to)}
	if v, set := c.Get(to); set {
		o, _ := c.Origin(to)
		if rank(r.d.base, o.File) >= rank(r.d.base, file) {
			f.detail = []string{fmt.Sprintf("%s = %s is set and wins", to, formatValue(v))}
			if file != drop && file != o.File {
				f.fix = fmt.Sprintf("delete %s from %s by hand; %s is set", wn.Key, t(file), to)
				f.ask, f.apply = "", nil
			}
			return
		}
		f.detail = []string{fmt.Sprintf("%s = %s outranks %s = %s in %s, once it moves to %s", wn.Key, value, to, formatValue(v), t(o.File), to)}
	}
	if file != drop || f.apply == nil {
		f.fix = fmt.Sprintf("move it by hand: in %s, set %s = %s and delete %s", t(file), to, value, wn.Key)
		f.ask, f.apply = "", nil
		return
	}
	f.fix = fmt.Sprintf("doctor moves %s to %s in %s", wn.Key, to, t(file))
	f.ask = fmt.Sprintf("Move %s to %s?", wn.Key, to)
	f.apply = func() error {
		if _, err := config.Set(r.d.base, to, value); err != nil {
			return err
		}
		// Set rewrote the file, so the old key's line is found again.
		c, err := config.Load(r.d.base)
		if err != nil {
			return err
		}
		for _, w := range c.Warnings() {
			if w.Key == wn.Key && w.Origin.File == file {
				return config.RemoveKey(w)
			}
		}
		return nil
	}
}

// rank is file's place in the config's merge order; a later file wins.
func rank(base, file string) int {
	files, _ := config.Files(base)
	for i, f := range files {
		if f == file {
			return i
		}
	}
	return -1
}

// emptiedTables removes, as part of the yes that removed wn, a table
// header in the same file the removal left empty, or says why it stays.
func (r *doctorRun) emptiedTables(wn config.Warning, seen map[string]bool, id func(config.Warning) string) {
	c, err := config.Load(r.d.base)
	if err != nil {
		return
	}
	for _, tw := range c.Warnings() {
		if !tw.Table() || tw.Origin.File != wn.Origin.File || !strings.HasPrefix(wn.Key, tw.Key+".") {
			continue
		}
		seen[id(tw)] = true
		where := tilde(tw.Origin.String(), r.d.home)
		if err := config.RemoveKey(tw); err != nil {
			fmt.Fprintf(r.w, "  left the [%s] header at %s: %s\n", tw.Key, where, byHandReason(err))
			r.left++
			continue
		}
		fmt.Fprintf(r.w, "  removed the [%s] header it left empty\n", tw.Key)
	}
}

// byHandReason is why RemoveKey left a key for the owner.
func byHandReason(err error) string {
	return strings.TrimPrefix(err.Error(), config.ErrByHand.Error()+": ")
}

// crontabFix is the next step for a crontab -l that fails.
const crontabFix = "recall changes the crontab only once `crontab -l` succeeds: fix what it says; only if `crontab -l` says you have none, `crontab /dev/null` creates an empty one"

// crontabDetail is what a failed crontab -l said.
func crontabDetail(err error) string {
	var ce *recur.CrontabError
	if errors.As(err, &ce) {
		return ce.Detail
	}
	return firstLine(err)
}

// crontabUnreadable: err is a crontab -l that failed.
func crontabUnreadable(err error) bool {
	var ce *recur.CrontabError
	return errors.As(err, &ce)
}

// writeCheck puts and deletes the test object in an s3 store with the run
// profile, after asking; --yes runs it and --dry-run doesn't.
func (r *doctorRun) writeCheck(ctx context.Context, env *archiveEnv) []finding {
	s := env.settings
	if s.Store.Kind != "s3" {
		return nil
	}
	key := s3setup.WriteCheckKey(s.Host)
	where := "s3://" + s.Store.S3.Bucket + "/" + key
	switch {
	case r.o.dryRun:
		fmt.Fprintf(r.w, "- bucket write: not checked; --dry-run writes nothing, and the check writes and deletes %s\n", where)
		return nil
	case !r.o.yes && r.d.ask == nil:
		fmt.Fprintf(r.w, "- bucket write: not checked; in a terminal, or with --yes, doctor writes and deletes %s\n", where)
		return nil
	case !r.o.yes:
		_ = r.w.Flush()
		yes, err := r.d.ask.Confirm(fmt.Sprintf("Write and delete %s to check the run profile can write?", where), true)
		if err != nil {
			r.stop = err
			fmt.Fprintln(r.w)
			return nil
		}
		if !yes {
			return nil
		}
	}
	st, err := r.d.openStore(ctx, env)
	if err == nil && st != nil {
		if err = store.CheckStoreCreds(ctx, st); err == nil {
			err = s3setup.WriteCheck(ctx, st, s.Store.S3.Bucket, s.Store.S3.Region, s.Host)
		}
	}
	if err == nil {
		return nil
	}
	if store.CredsFailure(err) {
		return []finding{{
			problem: "bucket write: " + err.Error(),
			detail:  []string{"observations wait in ~/.local/state/recall/pending/ until the run profile's credentials work, and each archive run checks only the last 4 weeks, so a longer wait needs `recall archive --lookback N`"},
			fix:     "fix the run profile's credentials, then run `recall config doctor` again",
		}}
	}
	msg := firstLine(err)
	if !store.IsDenied(err) && !strings.Contains(msg, " was refused; ") {
		msg = scrubStatus(msg, r.d.home)
	}
	return []finding{{
		problem: "bucket write: " + msg,
		detail:  []string{"observations wait in ~/.local/state/recall/pending/ until the run profile can write, and each archive run checks only the last 4 weeks, so a longer wait needs `recall archive --lookback N`"},
		fix:     "grant it to the run profile (docs/store.md has the run policy), then run `recall config doctor` again",
	}}
}

// doctorTimer compares the declared recur jobs with the scheduler; yes
// is --yes.
func doctorTimer(env *archiveEnv, d doctorDeps, yes bool) []finding {
	s := env.settings
	plan, sched, err := recur.PlanSync(s, d.scheduler, d.self, os.Getenv(config.EnvVar), d.home)
	if err != nil {
		fix := "check that " + d.scheduler + " works for your user, then run `recall config doctor` again"
		if crontabUnreadable(err) {
			fix = crontabFix
		}
		return []finding{{problem: fmt.Sprintf("timer: %s doesn't read: %s", d.scheduler, scrubStatus(firstLine(err), d.home)), fix: fix}}
	}
	if !plan.Stale() {
		return nil
	}
	does, ask := timerFix(plan.Changes)
	fix := "say yes, and doctor " + does
	switch {
	case yes:
		fix = "doctor " + does
	case d.ask == nil:
		fix = "doctor " + does + " in a terminal, or with --yes"
	}
	f := finding{
		problem: fmt.Sprintf("timer: %s doesn't match the declared jobs", d.scheduler),
		fix:     fix,
		ask:     ask, def: true, onYes: true,
		apply: func() error {
			_, err := sched.Sync(s.Recur.Jobs, false, io.Discard)
			return err
		},
	}
	byJob := map[string]recur.Change{}
	for _, c := range plan.Changes {
		if c.Job != "" {
			byJob[c.Job] = c
		}
	}
	for _, a := range plan.Actions {
		c := byJob[a.Job]
		switch a.Op {
		case "add", "load":
			state := "declared, not installed: "
			if c.Op == "update" {
				state = "declared, replaces the installed line: "
			}
			f.detail = append(f.detail, state+tilde(a.What, d.home))
		case "update":
			f.detail = append(f.detail, "installed, out of date: "+tilde(a.What, d.home))
		case "remove":
			state := "not declared"
			switch {
			case a.Job == "" || c.Op == "update":
				state = "out of date"
			case c.Off:
				state = "turned off"
			}
			f.detail = append(f.detail, "installed, "+state+": "+tilde(a.What, d.home))
		default:
			f.detail = append(f.detail, a.Op+": "+tilde(a.What, d.home))
		}
	}
	return []finding{f}
}

// timerFix says what a sync makes of changes, and the question that asks it.
func timerFix(changes []recur.Change) (does, ask string) {
	var added, updated, removed []string
	for _, c := range changes {
		switch c.Op {
		case "add":
			added = append(added, c.Job)
		case "update":
			updated = append(updated, c.Job)
		case "remove":
			removed = append(removed, c.Job)
		}
	}
	var parts []string
	for _, p := range []struct {
		verb  string
		names []string
	}{{"installs", added}, {"updates", updated}, {"removes", removed}} {
		if len(p.names) > 0 {
			parts = append(parts, p.verb+" "+jobsPhrase(p.names))
		}
	}
	switch {
	case len(parts) == 0:
		return "rewrites recall's lines in the crontab", "Update the timer?"
	case len(added) > 0 && len(updated)+len(removed) == 0:
		return parts[0], "Install " + jobsPhrase(added) + "?"
	case len(removed) > 0 && len(added)+len(updated) == 0:
		return parts[0], "Remove " + jobsPhrase(removed) + "?"
	}
	return joinAnd(parts), "Update the timer?"
}

// jobsPhrase names recur jobs as doctor's fixes do: "the timer", "the
// recur jobs a and b", or "the timer and the recur job a".
func jobsPhrase(jobs []string) string {
	var out, others []string
	for _, j := range jobs {
		if j == config.SyncJob {
			out = append(out, "the timer")
		} else if !slices.Contains(others, j) {
			others = append(others, j)
		}
	}
	if len(others) > 0 {
		out = append(out, "the recur "+plural(len(others), "job", "jobs")+" "+joinAnd(others))
	}
	return joinAnd(out)
}

// doctorCronTZ checks that cron reads recur.cron_tz.
func doctorCronTZ(env *archiveEnv, d doctorDeps) []finding {
	if d.scheduler != "cron" {
		return nil
	}
	w := recur.CronTZIgnored(env.settings.Recur.CronTZ, d.sysRoot, d.clk.Now())
	if w == "" {
		return nil
	}
	return []finding{{problem: "timer: " + w, fix: "`recall config set recur.cron_tz \"\"` or delete the key, then `recall recur sync`"}}
}

// doctorHostAndStore checks the store opens and that this machine's host
// is the one its archives carry, and pins an unset host on macOS.
func doctorHostAndStore(ctx context.Context, c *config.Config, env *archiveEnv, d doctorDeps) []finding {
	s := env.settings
	var out []finding
	var others []string
	// checked: the store read, so drift is known.
	checked := false
	st, err := d.openStore(ctx, env)
	switch {
	case err != nil:
		out = append(out, finding{problem: "store: unreachable: " + scrubStatus(firstLine(err), d.home), fix: "check the store.* settings and this machine's credentials; `recall status` shows the same error"})
	case st == nil:
		checked = true
	default:
		hosts, err := archiveHosts(ctx, st, env)
		if err != nil {
			out = append(out, finding{problem: "store: unreadable: " + scrubStatus(firstLine(err), d.home), fix: "`recall status` shows the same error"})
			break
		}
		checked = true
		if len(hosts) > 0 && !hosts[s.Host] {
			for h := range hosts {
				others = append(others, h)
			}
			sort.Strings(others)
		}
		if len(others) > 0 && archivedHere(env) {
			out = append(out, finding{
				problem: fmt.Sprintf("host: this machine has archived before, and the store holds no archive under %q", s.Host),
				detail:  []string{"the store holds archives from " + strings.Join(others, ", ")},
				fix:     "if one of those is this machine, `recall config set host <that name>`",
			})
		}
	}
	if _, set := c.Origin("host"); !set && d.goos == "darwin" {
		f := finding{
			problem: fmt.Sprintf("host: unset, so it follows the macOS hostname, now %q, which changes with the network", s.Host),
			detail:  []string{"each machine's archives sit under its host, so a new name starts a new set"},
		}
		switch {
		case len(others) > 0:
			f.detail = append(f.detail, "the store holds archives from "+strings.Join(others, ", ")+", none under "+s.Host)
			f.fix = "`recall config set host <name>`, with this machine's name in the store, or " + s.Host + " if it has none there"
		case !checked:
			f.detail = append(f.detail, "the store didn't read, so doctor can't tell whether this machine archived under another name")
			f.fix = "`recall config set host " + s.Host + "`, once the store reads and holds nothing from this machine under another name"
		default:
			f.fix = "`recall config set host " + s.Host + "`"
			f.ask = "Pin host to " + s.Host + "?"
			f.def, f.onYes = true, true
			f.apply = func() error {
				_, err := config.Set(d.base, "host", strconv.Quote(s.Host))
				return err
			}
		}
		out = append(out, f)
	}
	return out
}

// archiveHosts are the hosts the store holds archives from, for the
// enabled agents.
func archiveHosts(ctx context.Context, st store.Store, env *archiveEnv) (map[string]bool, error) {
	hosts := map[string]bool{}
	for _, h := range env.harnesses {
		keys, err := st.List(ctx, h.Name()+"/")
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if _, host, _, ok := archive.ParseKey(k); ok {
				hosts[host] = true
			}
		}
	}
	return hosts, nil
}

// archivedHere: this machine's last sync archived, or an older release's
// session-end hook did.
func archivedHere(env *archiveEnv) bool {
	if st, ok := loadSyncState(config.SyncStatePath(env.home)); ok {
		for _, step := range st.Steps {
			if step.Step == "archive" && step.Result == resultOK {
				return true
			}
		}
	}
	_, err := os.Stat(filepath.Join(hookStateDir(env), "hook-archive.stamp"))
	return err == nil
}

// doctorUpload reports recur jobs that run loop steps on a shared store
// while no job runs `recall sync`, the only command that uploads.
func doctorUpload(env *archiveEnv) []finding {
	s := env.settings
	if !config.SharedStore(s.Store.Kind) || s.Recur.JobRuns(config.UploadStep) {
		return nil
	}
	jobs := stepJobs(s)
	if len(jobs) == 0 {
		return nil
	}
	return []finding{{
		problem: fmt.Sprintf("upload: %s %s loop steps, and no recur job runs `recall sync`, which alone uploads observations to the store", jobsPhrase(jobs), plural(len(jobs), "runs", "run")),
		detail:  []string{"proposals miss this machine's observations until they reach the store"},
		fix:     "`recall init` offers the timer, which runs every step and replaces " + jobsPhrase(jobs),
	}}
}

// doctorWaiting reports observations that have waited too long to upload.
func doctorWaiting(env *archiveEnv, d doctorDeps) []finding {
	if env.settings.Store.Kind == "fs" {
		return nil
	}
	pending, marks := config.PendingDir(env.home), config.UploadedDir(env.home)
	oldest, err := store.OldestWaiting(pending, marks)
	if err != nil {
		return []finding{{problem: "observations: the waiting uploads don't read: " + scrubStatus(firstLine(err), d.home), fix: "check " + tilde(pending, d.home)}}
	}
	if oldest.IsZero() || d.clk.Now().Sub(oldest) <= waitTooLong {
		return nil
	}
	n, _ := store.Waiting(pending, marks)
	return []finding{{
		problem: fmt.Sprintf("observations: %d %s waited since %s to upload", n, plural(n, "has", "have"), oldest.Format("2006-01-02")),
		detail:  []string{"proposals miss them until they reach the store"},
		fix:     "`recall sync` uploads them; `recall status` shows why the last sync didn't",
	}}
}

// doctorGH checks gh for the pr publisher; it prints none of gh's output.
func doctorGH(ctx context.Context, env *archiveEnv, d doctorDeps) []finding {
	if env.settings.Learn.Review != "pr" {
		return nil
	}
	if _, err := d.lookPath(d.gh); err != nil {
		return []finding{{problem: "proposals: learn.review is pr, and gh isn't installed", fix: "install gh and run `gh auth login`, or `recall init --reconfigure` to send proposals as local branches"}}
	}
	if len(env.settings.Review.Credentials.Command) > 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, d.gh, "auth", "status")
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Run(); err != nil {
		return []finding{{problem: "proposals: learn.review is pr, and gh isn't signed in", fix: "`gh auth login`"}}
	}
	return nil
}

// doctorRunner checks the agent CLI the loop runs through is on PATH.
func doctorRunner(env *archiveEnv, d doctorDeps) []finding {
	r := env.settings.Learn.Runner
	cli := config.DefaultCLI(r)
	if cli == "" {
		return nil
	}
	if _, err := d.lookPath(cli); err != nil {
		return []finding{{
			problem: fmt.Sprintf("runner: learn.runner is %s, and %s isn't on PATH", r, cli),
			detail:  []string{"observe, propose, and apply run through it"},
			fix:     "install " + cli + ", or add its directory to PATH",
		}}
	}
	if cli, dir, def := timerCLIGap(env.settings, env.home, d.scheduler, d.lookPath); dir != "" {
		f := finding{
			problem: fmt.Sprintf("runner: the timer's PATH in recur.env leaves out %s, where %s is", tilde(dir, env.home), cli),
			detail:  []string{"observe, propose, and apply run through it on the timer"},
			fix:     "add " + tilde(dir, env.home) + " to the PATH in recur.env",
		}
		if def != "" {
			f.problem = fmt.Sprintf("runner: recur.env sets no PATH, and the scheduler's default, %s, leaves out %s, where %s is", def, tilde(dir, env.home), cli)
			f.fix = "add PATH=" + tilde(dir, env.home) + ":" + def + " to recur.env"
		}
		return []finding{f}
	}
	return nil
}

// timerCLIGap is the runner's CLI and the directory lookPath finds it in
// when the PATH a timer job that runs the runner gets leaves that
// directory out; dir is "" when there is no gap or no such job. def is the
// scheduler's default PATH when recur.env sets none.
func timerCLIGap(s *config.Settings, home, scheduler string, lookPath func(string) (string, error)) (cli, dir, def string) {
	cli = config.DefaultCLI(s.Learn.Runner)
	if cli == "" || !(s.Recur.JobRuns("observe") || s.Recur.JobRuns("propose")) {
		return cli, "", ""
	}
	found, err := lookPath(cli)
	if err != nil {
		return cli, "", ""
	}
	dirs, set := timerPATH(s, home, scheduler)
	if !set {
		def = schedulerPATH(scheduler)
	}
	for _, d := range dirs {
		if fi, err := os.Stat(filepath.Join(d, cli)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return cli, "", def
		}
	}
	return cli, filepath.Dir(found), def
}

// schedulerPATH is recur.DefaultPATH; tests swap it.
var schedulerPATH = recur.DefaultPATH

// timerPATH is the directories a recur job's PATH holds under the
// scheduler: the last PATH in recur.env, as recall recur run takes it,
// expanded with the scheduler's HOME and PATH, or the scheduler's default
// when recur.env sets none. An entry naming any other variable is left
// out, and a relative one is under home, where jobs start.
func timerPATH(s *config.Settings, home, scheduler string) (dirs []string, set bool) {
	path := schedulerPATH(scheduler)
	for _, e := range s.Recur.Env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			path, set = v, true
		}
	}
	if !set {
		return filepath.SplitList(path), false
	}
	path = strings.ReplaceAll(path, "~/", home+"/")
	for _, d := range filepath.SplitList(path) {
		known := true
		d = os.Expand(d, func(n string) string {
			switch n {
			case "HOME":
				return home
			case "PATH":
				return schedulerPATH(scheduler)
			}
			known = false
			return ""
		})
		if !known {
			continue
		}
		for _, x := range filepath.SplitList(d) {
			if x == "" {
				continue
			}
			if !filepath.IsAbs(x) {
				x = filepath.Join(home, x)
			}
			dirs = append(dirs, x)
		}
	}
	return dirs, true
}

// doctorContexts checks each context file is in a git checkout and
// reports what `recall lint` finds in them; it never edits one.
func doctorContexts(ctx context.Context, env *archiveEnv) []finding {
	t := func(p string) string { return tilde(p, env.home) }
	var out []finding
	dirs := loop.GitDirs(env.settings)
	for _, target := range env.settings.Learn.Targets {
		if _, ok := dirs.RepoRoot(ctx, target); !ok {
			out = append(out, finding{
				problem: t(target) + ": not in a git checkout, and review needs one",
				fix: gitInitFix(target, env.home) + ", or if its git directory is elsewhere, set " +
					"review.repos.<name>.path and review.repos.<name>.git_dir",
			})
		}
	}
	files := contextFiles(env)
	if len(files) == 0 {
		return out
	}
	l, err := newLinter(ctx, env, nil)
	if err == nil {
		lf, lerr := l.Run(files)
		if lerr == nil && len(lf) > 0 {
			f := finding{
				problem: fmt.Sprintf("context files: %d %s no longer here", len(lf), plural(len(lf), "path or command is", "paths or commands are")),
				fix:     "edit each line, or let the next proposal; list a path in lint.ignore to keep it",
			}
			for _, x := range lf {
				f.detail = append(f.detail, x.String())
			}
			return append(out, f)
		}
		err = lerr
	}
	if err != nil {
		out = append(out, finding{problem: "context files: lint failed: " + scrubStatus(firstLine(err), env.home), fix: "`recall lint` shows the whole error"})
	}
	return out
}

// doctorGitDirs checks each review.repos entry against the disk; it never
// changes a git config.
func doctorGitDirs(ctx context.Context, env *archiveEnv) []finding {
	t := func(p string) string { return tilde(p, env.home) }
	var out []finding
	add := func(fix, problem string, args ...any) {
		out = append(out, finding{problem: fmt.Sprintf(problem, args...), fix: fix})
	}
	dirs := loop.GitDirs(env.settings)
	repos := env.settings.Review.Repos
	first := map[string]string{} // real work tree -> its entry
	for _, name := range sortedNames(repos) {
		r, key := repos[name], "review.repos."+name
		tree, gitDir := review.Resolve(r.Path), review.Resolve(r.GitDir)
		if st, err := os.Stat(tree); err != nil || !st.IsDir() {
			add("`recall config set "+key+".path <directory>`", "%s.path: %s isn't a directory", key, t(r.Path))
			continue
		}
		if other := first[tree]; other != "" {
			add("keep one of the two tables", "%s.path: %s is the same directory as review.repos.%s.path", key, t(r.Path), other)
			continue
		}
		first[tree] = name
		if !r.Separate() {
			if err := dirs.Check(ctx, tree); err != nil {
				add("`git init "+t(r.Path)+"`, or `recall config set "+key+".git_dir <directory>` if its git directory is elsewhere",
					"%s.path: %s isn't a git checkout with its own .git: %s", key, t(r.Path), scrubStatus(firstLine(err), env.home))
			}
			continue
		}
		if st, err := os.Stat(gitDir); err != nil || !st.IsDir() {
			add("`recall config set "+key+".git_dir <directory>`", "%s.git_dir: %s isn't a directory", key, t(r.GitDir))
			continue
		}
		if err := dirs.Check(ctx, tree); err != nil {
			add("`recall config set "+key+".git_dir <directory>`", "%s.git_dir: git can't use %s: %s", key, t(r.GitDir), scrubStatus(firstLine(err), env.home))
			continue
		}
		if _, err := os.Lstat(filepath.Join(tree, ".git")); err == nil && !review.SameDir(review.FoundGitDir(ctx, tree), gitDir) {
			own := t(filepath.Join(tree, ".git"))
			add("remove "+key+".git_dir if "+own+" is the right one, or move "+own+" away",
				"%s: %s has its own .git, and recall uses %s instead", key, t(r.Path), t(r.GitDir))
		}
		if dirs.Unrelated(ctx, tree) {
			add("`recall config set "+key+".git_dir <directory>`",
				"%s.git_dir: %s has none of the files %s tracks, so the two look unrelated", key, t(r.Path), t(r.GitDir))
		}
		coreTree := review.SharedConfig(ctx, gitDir, "path", "core.worktree")
		if coreTree != "" {
			at := coreTree
			if !filepath.IsAbs(at) {
				at = filepath.Join(gitDir, at)
			}
			if !review.SameDir(at, tree) {
				add("`recall config set "+key+".path "+t(at)+"` if git is right",
					"%s: core.worktree in %s is %s, and recall uses %s", key, t(r.GitDir), t(at), t(r.Path))
			}
		}
		if review.SharedConfig(ctx, gitDir, "bool", "extensions.worktreeConfig") != "true" {
			continue
		}
		// Both settings then reach the worktrees proposals are staged in.
		for _, kv := range [][2]string{{"core.bare", review.SharedConfig(ctx, gitDir, "bool", "core.bare")}, {"core.worktree", coreTree}} {
			if kv[1] == "" || kv[1] == "false" {
				continue
			}
			add(fmt.Sprintf("`git --git-dir %s config --worktree %s %s`, then `git config --file %s --unset %s`",
				t(gitDir), kv[0], t(kv[1]), t(filepath.Join(gitDir, "config")), kv[0]),
				"%s: %s in %s breaks linked worktrees while extensions.worktreeConfig is on, so recall can't stage a proposal", key, kv[0], t(r.GitDir))
		}
	}
	return out
}

// gitInitFix is the git init that puts a context file in a checkout, the
// command in backticks; in a harness's own home, which holds
// credentials and state, the checkout ignores everything but that file.
func gitInitFix(target, home string) string {
	dir := filepath.Dir(target)
	fix := "`git init " + tilde(dir, home) + "`"
	if config.IsHarnessHome(dir, home) {
		fix += ", with a .gitignore that ignores everything there but " + filepath.Base(target)
	}
	return fix
}
