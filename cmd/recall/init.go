package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/micahhausler/recall"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/kiro"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/model/runners"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/micahhausler/recall/internal/store"
	"golang.org/x/term"
)

const initUsage = `Usage:
  recall init [--dry-run] [--reconfigure] [--advanced] [--claim]
  recall init --join s3://BUCKET [--dry-run]

Sets this machine up in a terminal: it asks a few questions, shows one
screen of what it will do, and changes nothing until you confirm. It can
set up a shared S3 store or join one. Safe to run again.

  --dry-run      show the screen and change nothing
  --reconfigure  ask every question again
  --advanced     also ask what nearly everyone leaves at its default
  --claim        make this machine the store's proposing machine
  --join s3://BUCKET
                 join the shared store another machine set up
`

// The answers to question 1.
const (
	answerOnly = iota
	answerFirst
	answerJoin
)

// initChoice is what the questions decided beyond config keys.
type initChoice struct {
	answers config.Answers
	// proposes: this machine is the store's proposing machine.
	proposes bool
	// window is the backfill window, "" for none.
	window     string
	proposeNow bool
	// stop: an answer init can't carry out.
	stop bool
	// s3 is the shared store question 1 set up or joined; nil otherwise.
	s3 *s3Setup
}

func cmdInit(args []string) int {
	f, code, ok := parseInitFlags(args)
	if !ok {
		return code
	}
	ask, code, ok := initPrompter(f)
	if !ok {
		return code
	}
	r, err := loadInitRun(f, ask)
	if err != nil {
		return fail(err)
	}
	failHome = r.env.home
	defer func() { failHome = "" }()
	if f.claim {
		return initClaim(r.ctx, r.env, ask, f.dryRun, r.base, r.pinHost)
	}
	r.readClaim()
	if code, done := r.askAll(); done {
		return code
	}
	if err := r.summarize(); err != nil {
		return fail(err)
	}
	if f.dryRun {
		return 0
	}
	if code, done := r.confirm(); done {
		return code
	}
	if code, done := r.s3Confirmed(); done {
		return code
	}
	if err := r.writeConfig(); err != nil {
		return fail(err)
	}
	return r.setUp()
}

// initFlags are init's flags.
type initFlags struct {
	dryRun, reconfigure, claim, advanced bool
	// joinBucket is --join's bucket.
	joinBucket string
}

// parseInitFlags parses init's flags; when ok is false init exits with code.
func parseInitFlags(args []string) (f initFlags, code int, ok bool) {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.BoolVar(&f.dryRun, "dry-run", false, "print the summary; change nothing")
	fs.BoolVar(&f.reconfigure, "reconfigure", false, "ask every question again")
	fs.BoolVar(&f.claim, "claim", false, "make this machine the store's proposing machine")
	fs.BoolVar(&f.advanced, "advanced", false, "ask the questions with a default right for nearly everyone")
	join := fs.String("join", "", "join the shared store at s3://<bucket>")
	fs.Usage = func() { fmt.Fprint(os.Stderr, initUsage) }
	if err := fs.Parse(args); err != nil {
		return f, 2, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "recall: init takes no argument %q\n", fs.Arg(0))
		fs.Usage()
		return f, 2, false
	}
	if f.claim && (f.advanced || f.reconfigure) {
		fmt.Fprintln(os.Stderr, "recall: init --claim asks only about the claim; run it without --advanced and --reconfigure")
		fs.Usage()
		return f, 2, false
	}
	if *join != "" {
		b, ok := strings.CutPrefix(*join, "s3://")
		b = strings.TrimSuffix(b, "/")
		if !ok || b == "" || strings.Contains(b, "/") {
			fmt.Fprintf(os.Stderr, "recall: --join takes s3://<bucket>, not %q\n", *join)
			return f, 2, false
		}
		if f.claim {
			fmt.Fprintln(os.Stderr, "recall: --join never takes the claim; join, then run recall init --claim")
			return f, 2, false
		}
		f.joinBucket = b
	}
	return f, 0, true
}

// initPrompter is the terminal init asks through, nil with no terminal;
// when ok is false init exits with code.
func initPrompter(f initFlags) (ask *prompt.Prompter, code int, ok bool) {
	interactive := initTerminal()
	if interactive {
		ask = prompt.New(initStdin, os.Stdout, initRaw)
	}
	if f.claim && !interactive && !f.dryRun {
		fmt.Fprintln(os.Stderr, "recall: run `recall init --claim` in a terminal; it asks before it moves the claim")
		return nil, 1, false
	}
	if !f.claim && !interactive && !f.dryRun && f.joinBucket == "" {
		fmt.Fprintln(os.Stderr, "recall: run `recall init` in a terminal; it asks a few questions and changes nothing until you confirm "+
			"(`recall init --dry-run` prints what it would do)")
		return nil, 1, false
	}
	return ask, 0, true
}

// initRun is one init: what it read, what it was told, and what it writes.
type initRun struct {
	ctx      context.Context
	ask      *prompt.Prompter
	flags    initFlags
	base     string
	existing bool
	c        *config.Config
	env      *archiveEnv
	pin      config.KV
	pinHost  bool
	// storeClaim is the store's proposing machine before init.
	storeClaim string
	claimErr   error
	sv         sessionSurvey
	ch         initChoice
	plan       []config.KV
	// after is the settings with the plan applied.
	after *config.Settings
	// installTimer: the scheduler lacks a declared job or is out of date.
	installTimer bool
	// schedErr: the scheduler couldn't be read, so init installs nothing.
	schedErr error
}

// loadInitRun reads the config and the environment init works on.
func loadInitRun(f initFlags, ask *prompt.Prompter) (*initRun, error) {
	r := &initRun{ctx: context.Background(), ask: ask, flags: f}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	r.base = config.DefaultBase(home)
	files, err := config.Files(r.base)
	if err != nil {
		return nil, err
	}
	r.existing = len(files) > 0
	if r.c, err = loadConfig(r.base); err != nil {
		return nil, err
	}
	if r.env, err = initEnv(); err != nil {
		return nil, err
	}
	r.pin, r.pinHost = hostPin(r.c, initGOOS, r.env.settings.Host)
	return r, nil
}

// readClaim reads the store's claim, only for an fs store: nothing is
// written before the confirmation, and another store isn't read until after.
func (r *initRun) readClaim() {
	if storeLater(r.env) {
		return
	}
	if st, err := initStore(r.ctx, r.env, true); err != nil {
		r.claimErr = err
	} else if st != nil {
		r.storeClaim, r.claimErr = storeReducer(r.ctx, st)
	}
}

// askAll asks the plain questions, the advanced ones, and the window;
// when done is true init exits with code.
func (r *initRun) askAll() (code int, done bool) {
	r.sv = surveySessions(r.ctx, r.env)
	ch, err := askInit(r.ctx, r.ask, r.c, r.env, initFacts{existing: r.existing, reconfigure: r.flags.reconfigure,
		claim: r.storeClaim, claimErr: r.claimErr, survey: r.sv,
		dryRun: r.flags.dryRun, joinBucket: r.flags.joinBucket})
	if err != nil {
		return initAborted(err), true
	}
	if ch.s3 != nil {
		r.storeClaim, r.claimErr = ch.s3.claim, nil
	}
	if ch.stop {
		return 1, true
	}
	r.ch = ch
	if r.flags.advanced {
		if err := askAdvanced(r.ctx, r.ask, r.c, r.env, &r.ch, r.flags.reconfigure); err != nil {
			return initAborted(err), true
		}
		// The agents, runner, and observe model decide what observing costs.
		if a := r.ch.answers; len(a.Off) > 0 || len(a.On) > 0 || a.Models["map"] != "" || a.Efforts["map"] != "" {
			planned, _ := config.Fresh(r.c, a, "")
			env, err := advancedEnv(r.c, r.env, planned)
			if err != nil {
				return fail(err), true
			}
			r.env = env
			r.sv = surveySessions(r.ctx, r.env)
		}
	}
	if err := askWindow(r.ask, r.env, r.sv, &r.ch); err != nil {
		return initAborted(err), true
	}
	return 0, false
}

// summarize plans the config and prints the summary screen.
func (r *initRun) summarize() error {
	var later []string
	if r.ch.s3 != nil && !r.ch.s3.join {
		if later = s3LaterFiles(r.c, r.ch.s3, r.env.home); len(later) > 0 {
			r.ch.proposes, r.ch.proposeNow, r.ch.answers.Proposes = false, false, false
		}
	}
	plan, notes := config.Fresh(r.c, r.ch.answers, os.Getenv("PATH"))
	notes = append(notes, later...)
	if r.pinHost {
		plan = append([]config.KV{r.pin}, plan...)
	}
	if r.claimErr != nil && r.ch.s3 == nil {
		notes = append(notes, fmt.Sprintf("this machine proposes nothing: couldn't read which machine proposes for the store (%v)", firstLine(r.claimErr)))
	}
	after, err := r.c.With(plan).Settings(r.env.home, r.env.settings.Host)
	if err != nil {
		return err
	}
	r.plan, r.after = plan, after
	if r.ch.s3 != nil {
		if err := r.ch.s3.printPolicies(after); err != nil {
			return err
		}
	}
	notePrices(plan, after.Learn.Runner)
	sum := gatherInitSummary(r.ctx, r.env, after, plan, notes, r.base, r.storeClaim, r.ch, r.sv)
	sum.storeLater = storeLater(r.env) || (r.ch.s3 != nil && !r.ch.s3.join)
	if r.ch.s3 != nil {
		sum.s3, sum.join, sum.awsCalls = true, r.ch.s3.join, r.ch.s3.calls(after.Host, r.ch.proposes, r.ch.proposes && r.ch.proposeNow && r.ch.window != "")
		sum.s3Weekly = s3Weekly(r.env)
		sum.mayCreate = !r.ch.s3.join && r.ch.s3.admin != nil
	}
	_, sum.runnerSet = r.c.Get("learn.runner")
	r.installTimer = sum.schedStale && sum.schedErr == nil
	r.schedErr = sum.schedErr
	writeInitSummary(os.Stdout, sum)
	return nil
}

// confirm asks "Good to go?", unless no terminal asks; when done is true
// init exits with code.
func (r *initRun) confirm() (code int, done bool) {
	fmt.Println()
	if r.ask == nil {
		return 0, false
	}
	ok, err := r.ask.Confirm("Good to go?", true)
	if err != nil {
		return initAborted(err), true
	}
	if !ok {
		fmt.Println("init: nothing changed")
		return 0, true
	}
	fmt.Println()
	return 0, false
}

// s3Confirmed reads a joined bucket, or sets up a new one and plans again;
// when done is true init exits with code.
func (r *initRun) s3Confirmed() (code int, done bool) {
	p := r.ch.s3
	switch {
	case p == nil:
		return 0, false
	case p.join:
		if err := p.readStore(r.ctx); err != nil {
			fmt.Printf("init: %s; nothing changed.\n", errText(err))
			return 1, true
		}
		return 0, false
	}
	if err := p.setUp(r.ctx, r.after.Host); err != nil {
		return initSetupFailed(r.ctx, r.env, r.after, r.ch, err), true
	}
	// The bucket may have resolved, and another machine may hold the claim.
	r.ch.answers.S3 = p.answer()
	if holder := p.claim; holder != "" && holder != r.after.Host {
		r.ch.proposes, r.ch.answers.Proposes = false, false
		fmt.Printf("claim: %s is this store's proposing machine, so this machine archives and observes only, and init writes no review or repo keys; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", holder, holder)
	}
	r.plan, _ = config.Fresh(r.c, r.ch.answers, os.Getenv("PATH"))
	if r.pinHost {
		r.plan = append([]config.KV{r.pin}, r.plan...)
	}
	return 0, false
}

// writeConfig writes the plan to the drop-in.
func (r *initRun) writeConfig() error {
	for _, kv := range r.plan {
		if _, err := config.Set(r.base, kv.Key, kv.Value); err != nil {
			return err
		}
	}
	if len(r.plan) > 0 {
		fmt.Printf("config: set %d key(s) in %s\n", len(r.plan), tilde(filepath.Join(filepath.Dir(r.base), "config.d", config.SetFile), r.env.home))
	}
	return nil
}

// setUp carries out the written config: store, claim, timer, checks,
// Kiro power, rules, and backfill, then prints the next steps.
func (r *initRun) setUp() int {
	// Reload: the plan may have set keys.
	env, err := initEnv()
	if err != nil {
		return fail(err)
	}
	r.env = env
	if r.ch.s3 != nil {
		if msg := s3Overridden(r.base, env.settings.Store.S3, r.ch.s3, env.home); msg != "" {
			fmt.Println(msg)
			r.ch.proposes, r.ch.proposeNow = false, false
		}
	}
	if err := r.openStore(); err != nil {
		return fail(err)
	}
	r.recordClaim()
	timerOK := r.schedErr == nil
	_, declared := r.env.settings.Recur.Jobs[config.SyncJob]
	switch {
	case !timerOK:
		// the summary named the error
	case r.installTimer:
		timerOK = installTimer(r.env)
	case declared:
		fmt.Printf("timer: %s is installed and current; nothing changed\n", config.SyncJob)
	}
	claude := r.warn()
	initKiroPower(r.ctx, os.Stdout, r.env.settings)
	if code := learnRulesSync(r.ctx, r.env); code != 0 {
		return code
	}
	observed := initBackfill(r.ctx, r.env, r.ch.window, r.ch.proposes && r.ch.proposeNow)
	printInitNext(r.env.settings, r.ch, claude, observed, timerOK, crontabUnreadable(r.schedErr))
	return 0
}

// openStore creates an fs store and says where the store is.
func (r *initRun) openStore() error {
	s := r.env.settings
	switch s.Store.Kind {
	case "fs":
	case "s3":
		fmt.Printf("store: s3://%s\n", s.Store.S3.Bucket)
		return nil
	default:
		fmt.Printf("store: %s, as configured\n", s.Store.Kind)
		return nil
	}
	if _, _, err := openStore(r.ctx, r.env); err != nil {
		return err
	}
	fmt.Printf("store: %s\n", tilde(s.Store.Path, r.env.home))
	return nil
}

// recordClaim claims the store for this machine when it proposes: the
// first claim wins, and a rerun on the same host changes nothing.
func (r *initRun) recordClaim() {
	if !r.ch.proposes {
		return
	}
	host := r.env.settings.Host
	if st, _, err := openStore(r.ctx, r.env); err != nil {
		fmt.Printf("warning: couldn't record this host as the store's proposing machine: %s\n", scrubOut(errText(err)))
	} else if err := claimReducer(r.ctx, st, host); err != nil {
		fmt.Printf("warning: couldn't record this host as the store's proposing machine: %s\n", scrubOut(errText(err)))
	} else if holder, err := storeReducer(r.ctx, st); err == nil && holder != host {
		fmt.Printf("claim: %s claimed this store first, so %s is its proposing machine and this machine won't propose; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", holder, holder, holder)
		r.ch.proposes = false
	}
}

// warn prints the runner CLI and GUI PATH warnings, and reports whether
// the claude harness is on.
func (r *initRun) warn() (claude bool) {
	s := r.env.settings
	if bin := config.DefaultCLI(s.Learn.Runner); bin != "" && r.env.runner == nil {
		if _, err := exec.LookPath(bin); err != nil {
			fmt.Printf("warning: %s isn't on PATH; observe, propose, and apply run through it\n", bin)
		}
	}
	_, claude = s.Harnesses[config.HarnessClaude]
	if exe, err := os.Executable(); err == nil && claude {
		if msg := offGUIPath(exe, guiPaths(runtime.GOOS)); msg != "" {
			fmt.Println(msg)
		}
	}
	return claude
}

// printInitNext prints the numbered next steps; timerOK is false when
// the scheduler couldn't be read or installing the timer failed, and
// crontabErr when crontab -l failed.
func printInitNext(s *config.Settings, ch initChoice, claude, observed, timerOK, crontabErr bool) {
	fmt.Println("\nNext:")
	n := 0
	step := func(format string, args ...any) {
		n++
		fmt.Printf("  %d. "+format+"\n", append([]any{n}, args...)...)
	}
	if claude {
		step("Install the plugin, which carries the keep skill and the session-start hook:")
		fmt.Println("       claude plugin marketplace add micahhausler/recall && claude plugin install recall@recall")
	}
	timer, timerOn := s.Recur.Jobs[config.SyncJob]
	switch {
	case timerOn && !timerOK && crontabErr:
		step("The timer isn't installed: recall changes your crontab only once `crontab -l` succeeds. " +
			"Fix the error above; if you have no crontab, `crontab /dev/null` creates an empty one. Then run `recall recur sync`.")
	case timerOn && !timerOK:
		step("The timer isn't installed; fix the error above, then run `recall recur sync`.")
	case timerOn:
		step("The timer runs `recall sync` %s; `recall status` shows its last run.", config.ScheduleWords(timer.Schedule))
	case anyStepCovered(s):
		step("Your recur jobs run the loop (`recall recur list`); `recall init --reconfigure` replaces them with the `recall sync` timer.")
	default:
		step("Run `recall sync` each week, or `recall init --reconfigure` to schedule it.")
	}
	if ch.proposes && !s.Recur.Covers(config.StepLearn) && !(s.Hooks.LearnEvery > 0 && config.HookRunsLoop(s.Harnesses)) {
		step("Nothing proposes on a schedule on this machine; `recall sync` or `recall propose` sends proposals when you run it.")
	}
	if !observed {
		step("See what a first pass over your sessions would cost, then run it:")
		fmt.Printf("       recall observe --since %dd --dry-run\n", mapWindowDays)
		if ch.proposes {
			fmt.Printf("       recall observe --since %dd && recall propose\n", mapWindowDays)
		} else {
			fmt.Printf("       recall observe --since %dd\n", mapWindowDays)
		}
	}
	if ch.s3 != nil && !ch.s3.join {
		if p := s.Store.S3.Profile; p != "" {
			step("On each other machine, run this and choose the run profile " + p + " when init asks:")
		} else {
			step("On each other machine, with the default credential chain's credentials there:")
		}
		fmt.Printf("       recall init --join s3://%s\n", s.Store.S3.Bucket)
	}
	if ch.s3 != nil && ch.s3.join {
		step("`recall config doctor` checks the run profile can write to the bucket.")
	}
	if ch.proposes {
		step("Review what it proposes: learn.review is %q (recall proposals).", s.Learn.Review)
		if _, err := runners.OpenEditor(s.Learn.Runner); errors.Is(err, model.ErrNoEditor) {
			fmt.Printf("     learn.runner %q %v, so it applies with no tools and recall writes the files it returns.\n", s.Learn.Runner, model.ErrNoEditor)
		}
	}
}

// initAborted ends an init whose question got no answer.
func initAborted(err error) int {
	switch {
	case errors.Is(err, prompt.ErrInterrupt):
		fmt.Println("init: interrupted; nothing changed")
		return 130
	case errors.Is(err, io.EOF):
		fmt.Println("\ninit: no answer; nothing changed")
		return 1
	}
	return fail(err)
}

// initFacts is what init read before asking.
type initFacts struct {
	existing, reconfigure bool
	claim                 string
	claimErr              error
	survey                sessionSurvey
	dryRun                bool
	// joinBucket is --join's bucket.
	joinBucket string
}

// askInit asks the questions whose keys no file sets, or all of them with
// reconfigure; with no prompter every answer is its default.
func askInit(ctx context.Context, ask *prompt.Prompter, c *config.Config, env *archiveEnv, f initFacts) (initChoice, error) {
	q := &initQuestions{ctx: ctx, ask: ask, c: c, env: env, f: f}
	q.ch.answers = config.Answers{Reconfigure: f.reconfigure}
	for _, name := range config.KnownHarnesses {
		if src := config.DefaultSource(name, env.home); src != "" && pathExists(src) {
			q.ch.answers.Detected = append(q.ch.answers.Detected, name)
		}
	}
	if err := q.askStore(); err != nil || q.ch.stop {
		return q.ch, err
	}
	switch {
	case q.ch.s3 != nil && q.ch.s3.join:
		// A joining machine never proposes.
		q.ch.proposes = false
	case q.ch.s3 != nil:
		q.ch.proposes = true
	default:
		q.ch.proposes = f.claimErr == nil && (f.claim == "" || f.claim == env.settings.Host)
	}
	q.ch.answers.Proposes = q.ch.proposes
	for _, step := range []func() error{q.askReview, q.askRepos, q.askTimer} {
		if err := step(); err != nil {
			return q.ch, err
		}
	}
	return q.ch, nil
}

// initQuestions is askInit's state: what it reads and what it was told.
type initQuestions struct {
	ctx context.Context
	ask *prompt.Prompter
	c   *config.Config
	env *archiveEnv
	f   initFacts
	ch  initChoice
}

// unset: no file sets key, or init asks again anyway.
func (q *initQuestions) unset(key string) bool {
	_, ok := q.c.Get(key)
	return !ok || q.f.reconfigure
}

func (q *initQuestions) choose(question, help string, opts []prompt.Option, def int) (int, error) {
	if q.ask == nil {
		return def, nil
	}
	return q.ask.Choose(question, help, opts, def)
}

// askStore asks whether this machine writes proposals.
func (q *initQuestions) askStore() error {
	if q.f.joinBucket != "" {
		return q.s3Answer(askJoin(q.ctx, q.ask, q.c, q.env, q.f.joinBucket))
	}
	if !q.unset("store.kind") {
		return nil
	}
	// The default keeps a configured shared store.
	def, shared := answerOnly, false
	if _, set := q.c.Get("store.kind"); set && q.env.settings.Store.Kind != "fs" {
		shared, def = true, answerFirst
		if q.f.claim != "" && q.f.claim != q.env.settings.Host {
			def = answerJoin
		}
	}
	i, err := q.choose("Will this machine write proposals?",
		"One machine turns your sessions into proposals; any others only upload theirs.",
		[]prompt.Option{{Label: "yes, it's my only machine"}, {Label: "yes, and other machines will join"}, {Label: "no, join an existing store"}}, def)
	if err != nil {
		return err
	}
	switch {
	case i == answerOnly:
		q.ch.answers.Store = "fs"
	case shared && i == def:
		// keep the configured store
	case i == answerFirst:
		return q.s3Answer(askS3First(q.ctx, q.ask, q.c, q.env))
	default:
		return q.s3Answer(askJoin(q.ctx, q.ask, q.c, q.env, ""))
	}
	return nil
}

// s3Answer records the shared store question 1 set up or joined; an
// errStop stops init.
func (q *initQuestions) s3Answer(p *s3Setup, err error) error {
	var stop errStop
	if errors.As(err, &stop) {
		fmt.Printf("\ninit: %s; nothing changed.\n", stop.msg)
		q.ch.stop = true
		return nil
	}
	if err != nil {
		return err
	}
	q.ch.s3 = p
	q.ch.answers.Store, q.ch.answers.S3 = "s3", p.answer()
	return nil
}

// askReview asks how to review proposals.
func (q *initQuestions) askReview() error {
	if !q.ch.proposes || !q.unset("learn.review") {
		return nil
	}
	ghErr := ghSignedIn(q.ctx)
	pr := prompt.Option{Label: "a pull request on each repo's remote"}
	if ghErr != nil {
		pr.Unavailable = ghErr.Error()
	}
	def := 0
	current := q.env.settings.Learn.Review
	if _, set := q.c.Get("learn.review"); ghErr == nil && current == "pr" && (set || q.f.existing) {
		def = 1 // what this machine already uses
	}
	i, err := q.choose("How do you want to review proposals?", "Each proposal is one commit you can drop before it lands.",
		[]prompt.Option{{Label: "a local branch in each checkout"}, pr}, def)
	if err != nil {
		return err
	}
	q.ch.answers.Review = []string{"branch", "pr"}[i]
	return nil
}

// askRepos asks which repos may get proposals.
func (q *initQuestions) askRepos() error {
	env, a := q.env, &q.ch.answers
	var items []prompt.Item
	if q.ch.proposes && q.unset("learn.repos") {
		seen := map[string]bool{}
		for _, r := range q.f.survey.repos {
			seen[r.root] = true
			items = append(items, prompt.Item{Label: tilde(r.root, env.home), Note: fmt.Sprintf("%d %s", r.sessions, plural(r.sessions, "session", "sessions")),
				Checked: q.f.reconfigure && containsString(env.settings.Learn.Repos, r.root)})
		}
		if q.f.reconfigure {
			for _, r := range env.settings.Learn.Repos {
				if !seen[r] {
					items = append(items, prompt.Item{Label: tilde(r, env.home), Note: "configured", Checked: true})
				}
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	a.Repos = []string{}
	if q.ask == nil {
		return nil
	}
	picked, err := q.ask.Pick("Which of these repos may get proposals to their own context files?",
		"A pull request there may be read by others. Type to filter, Space checks, Enter confirms; none is fine.", items)
	if err != nil {
		return err
	}
	for _, i := range picked {
		a.Repos = append(a.Repos, items[i].Label)
	}
	return nil
}

// askTimer asks whether to run `recall sync` on the timer.
func (q *initQuestions) askTimer() error {
	c := q.c
	if !q.unset("recur.jobs."+config.SyncJob+".command") || !(q.f.reconfigure || !anyStepCovered(q.env.settings)) {
		return nil
	}
	what := "archives and observes"
	if q.ch.proposes {
		what = "archives, observes, and proposes"
	}
	def := 0
	if on, ok := c.Get("recur.jobs." + config.SyncJob + ".enabled"); ok && on == false {
		def = 1
	}
	if old := stepJobs(q.env.settings); len(old) > 0 {
		what += ", and turns off " + strings.Join(old, ", ") + ", which it replaces"
	}
	i, err := q.choose("Run automatically?", "",
		[]prompt.Option{{Label: "yes: " + config.ScheduleWords(config.TimerSchedule(c)) + ", `recall sync` " + what}, {Label: "no: I'll run `recall sync` myself"}}, def)
	if err != nil {
		return err
	}
	q.ch.answers.Schedule = i == 0
	return nil
}

// askWindow asks whether to observe now, counted with env and sv, and
// whether to propose right after.
func askWindow(ask *prompt.Prompter, env *archiveEnv, sv sessionSurvey, ch *initChoice) error {
	choose := func(question, help string, opts []prompt.Option, def int) (int, error) {
		if ask == nil {
			return def, nil
		}
		return ask.Choose(question, help, opts, def)
	}
	if why := cantObserve(env, sv); why != "" {
		fmt.Printf("\nSee results now? Not offered: %s\n", why)
		return nil
	}
	opts := make([]prompt.Option, 0, len(initWindows)+1)
	for _, w := range initWindows {
		e := sv.window(w)
		label := windowPhrase(w) + ": "
		if n := e.observe + e.judge; n == 0 {
			label += "nothing to observe"
		} else {
			label += mapEstimate(env.settings, n, e.chars, loadedContextChars(env.settings.Learn.Runner, env.home))
		}
		opts = append(opts, prompt.Option{Label: label})
	}
	opts = append(opts, prompt.Option{Label: "no, not now"})
	def := 1
	if ask == nil && ch.s3 != nil && ch.s3.join {
		def = len(initWindows) // with no one at the terminal, no model calls
	}
	i, err := choose("See results now?", "Init observes your sessions after you confirm, then prints what recall noticed.", opts, def)
	if err != nil {
		return err
	}
	if i < len(initWindows) {
		ch.window = initWindows[i]
	}
	if ch.proposes && ch.window != "" {
		i, err := choose("Send proposals now, or at the next sync?", "",
			[]prompt.Option{{Label: "now, right after the report"}, {Label: "at the next sync"}}, 0)
		if err != nil {
			return err
		}
		ch.proposeNow = i == 0
	}
	return nil
}

// stepJobs names the enabled recur jobs other than the timer that run a
// loop step.
func stepJobs(s *config.Settings) []string {
	var out []string
	for _, name := range sortedNames(s.Recur.Jobs) {
		j := s.Recur.Jobs[name]
		if name == config.SyncJob {
			continue
		}
		for _, step := range []string{config.StepArchive, config.StepMap, config.StepLearn} {
			if config.RunsStep(j.Command, step) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// anyStepCovered reports whether an enabled recur job runs a loop step.
func anyStepCovered(s *config.Settings) bool {
	return s.Recur.Covers(config.StepArchive) || s.Recur.Covers(config.StepMap) || s.Recur.Covers(config.StepLearn)
}

// cantObserve says why init can't observe now, or "".
func cantObserve(env *archiveEnv, sv sessionSurvey) string {
	if env.runner == nil {
		if bin := config.DefaultCLI(env.settings.Learn.Runner); bin != "" {
			if _, err := exec.LookPath(bin); err != nil {
				return bin + " isn't on PATH, and observe runs through it"
			}
		}
	}
	if sv.err != nil {
		return "couldn't read the sessions on disk: " + firstLine(sv.err)
	}
	return ""
}

// ghSignedIn checks that gh is installed and signed in.
func ghSignedIn(ctx context.Context) error {
	if _, err := exec.LookPath(initGH); err != nil {
		return fmt.Errorf("%s isn't installed", initGH)
	}
	if err := exec.CommandContext(ctx, initGH, "auth", "status").Run(); err != nil {
		return fmt.Errorf("%s isn't signed in; run gh auth login, then recall init --reconfigure", initGH)
	}
	return nil
}

// recurPlanned reports whether the plan changes a recur key, so the
// scheduler needs a sync.
func recurPlanned(plan []config.KV) bool {
	for _, kv := range plan {
		if strings.HasPrefix(kv.Key, "recur.") {
			return true
		}
	}
	return false
}

// installTimer reconciles the recur jobs, the timer among them, with the
// scheduler, and reports whether it did.
func installTimer(env *archiveEnv) bool {
	warn := func(err error) {
		fmt.Printf("warning: couldn't install the timer: %v; `recall recur sync` installs it\n", err)
	}
	self, err := os.Executable()
	if err != nil {
		warn(err)
		return false
	}
	setup, err := recur.LoadSetup(env.settings, self, os.Getenv(config.EnvVar), env.home)
	if err != nil {
		warn(err)
		return false
	}
	sched, err := recur.New(initScheduler, setup)
	if err != nil {
		warn(err)
		return false
	}
	if _, err := sched.Sync(env.settings.Recur.Jobs, false, prefixWriter{"timer: "}); err != nil {
		warn(err)
		return false
	}
	if j, ok := env.settings.Recur.Jobs[config.SyncJob]; ok {
		fmt.Printf("timer: %s runs `%s` on %q (%s)\n", config.SyncJob, j.Command, j.Schedule, initScheduler)
	} else {
		fmt.Printf("timer: %s is off\n", config.SyncJob)
	}
	return true
}

// initClaim moves the store's claim to this machine once the owner says
// yes. An fs store is read before the yes, and any other kind only after
// it, so --dry-run reads it not at all; with pinHost, host is pinned first.
func initClaim(ctx context.Context, env *archiveEnv, ask *prompt.Prompter, dryRun bool, base string, pinHost bool) int {
	m := &claimMove{ctx: ctx, env: env, host: env.settings.Host, later: storeLater(env)}
	if code, done := m.read(); done {
		return code
	}
	m.describe(pinHost)
	if dryRun {
		fmt.Println("init --claim --dry-run: nothing changed")
		return 0
	}
	return m.confirmAndWrite(ask, base, pinHost)
}

// claimMove is one init --claim: this machine, and the claim it replaces.
type claimMove struct {
	ctx   context.Context
	env   *archiveEnv
	host  string
	later bool
	// claim is the machine that holds the claim, "" for none.
	claim string
}

// read reads an fs store's claim; when done is true init exits with code.
func (m *claimMove) read() (code int, done bool) {
	if m.later {
		return 0, false
	}
	// A missing fs store reads as unclaimed.
	if st, err := initStore(m.ctx, m.env, true); err != nil {
		return fail(err), true
	} else if st != nil {
		if m.claim, err = storeReducer(m.ctx, st); err != nil {
			return fail(err), true
		}
	}
	if m.claim == m.host {
		fmt.Printf("claim: %s (this machine) is already this store's proposing machine; nothing changed\n", m.host)
		return 0, true
	}
	return 0, false
}

// describe prints what moving the claim changes.
func (m *claimMove) describe(pinHost bool) {
	switch {
	case m.later:
		fmt.Printf("This machine is %s; init reads which machine proposes for %s once you confirm.\n", m.host, storeLabel(m.env.settings, m.env.home))
		fmt.Println("With the claim here, this machine's timer proposes and runs the configured imports, and any machine that held it stops doing both.")
	case m.claim == "":
		fmt.Printf("No machine proposes for this store yet; this machine is %s.\n", m.host)
		fmt.Println("With the claim here, this machine's timer proposes and runs the configured imports.")
	default:
		fmt.Printf("%s is this store's proposing machine; this machine is %s.\n", m.claim, m.host)
		fmt.Printf("With the claim here, this machine's timer proposes and runs the configured imports, and %s stops doing both.\n", m.claim)
	}
	fmt.Println("Each import remembers what it fetched on the machine that ran it, so the first import here fetches everything again.")
	if pinHost {
		fmt.Printf("host is unset, and macOS changes the hostname after a name clash on the network, so init first pins host to %s.\n", m.host)
	}
}

// confirmAndWrite asks, then pins host and writes the claim.
func (m *claimMove) confirmAndWrite(ask *prompt.Prompter, base string, pinHost bool) int {
	host := m.host
	q := fmt.Sprintf("Make %s the proposing machine?", host)
	switch {
	case m.later:
		q = fmt.Sprintf("Make %s the proposing machine, moving the claim from any machine that holds it?", host)
	case m.claim != "":
		q = fmt.Sprintf("Move the claim from %s to %s?", m.claim, host)
	}
	ok, err := ask.Confirm(q, false)
	if err != nil {
		return initAborted(err)
	}
	if !ok {
		fmt.Println("init: nothing changed")
		return 0
	}
	if pinHost {
		if _, err := config.Set(base, "host", strconv.Quote(host)); err != nil {
			return fail(err)
		}
		fmt.Printf("config: host = %q\n", host)
	}
	st, _, err := openStore(m.ctx, m.env)
	if err != nil {
		return fail(err)
	}
	if m.later {
		if m.claim, err = storeReducer(m.ctx, st); err != nil {
			return fail(err)
		}
		if m.claim == host {
			fmt.Printf("claim: %s (this machine) is already this store's proposing machine\n", host)
			return 0
		}
	}
	if err := st.Put(m.ctx, reducerKey, strings.NewReader(host+"\n")); err != nil {
		return fail(err)
	}
	if m.claim == "" {
		fmt.Printf("claim: %s proposes for this store now\n", host)
	} else {
		fmt.Printf("claim: moved from %s to %s; %s proposes for this store now\n", m.claim, host, host)
	}
	return 0
}

// storeLater: init reads the store only after the confirmation, since
// it isn't a local directory.
func storeLater(env *archiveEnv) bool { return env.settings.Store.Kind != "fs" }

// hostPin is the host key init writes on macOS when no file sets it, so
// the store's keys and claim don't follow a hostname that drifts.
func hostPin(c *config.Config, goos, host string) (config.KV, bool) {
	if _, set := c.Get("host"); set || goos != "darwin" || host == "" {
		return config.KV{}, false
	}
	return config.KV{Key: "host", Value: strconv.Quote(host),
		Why: "name this machine " + host + " in the store: host pins the short hostname, which macOS changes after a name clash on the network"}, true
}

// initEnv loads the config init works on, initStdin is where init reads
// its answers, initTerminal says whether a person is there to give them,
// initRaw puts that terminal in raw mode, initScheduler installs the
// timer, initGH is the gh question 2 checks, and initGOOS decides whether
// init pins host; tests swap them.
var (
	initEnv                 = loadArchiveEnv
	initStdin     io.Reader = os.Stdin
	initTerminal            = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	initRaw                 = prompt.Terminal(os.Stdin)
	initScheduler           = recur.ForOS()
	initGH                  = "gh"
	initGOOS                = runtime.GOOS
)

// kiroPowerCLI is the Kiro CLI initKiroPower installs through.
var kiroPowerCLI = config.DefaultCLI(config.HarnessKiro)

// initKiroPower installs the skills built into the binary into Kiro as a
// power when the kiro harness is on, and reports whether they are
// installed. A missing or failing CLI is a warning: init never fails on it.
func initKiroPower(ctx context.Context, w io.Writer, s *config.Settings) bool {
	if _, on := s.Harnesses[config.HarnessKiro]; !on {
		return false
	}
	power := recall.KiroPower()
	names, err := kiro.PowerSkills(power)
	if err != nil {
		fmt.Fprintf(w, "warning: couldn't read the Kiro power built into recall: %v\n", err)
		return false
	}
	skills := skillNames(names)
	if _, err := exec.LookPath(kiroPowerCLI); err != nil {
		fmt.Fprintf(w, "warning: %s isn't on PATH, so Kiro doesn't have the %s; rerun recall init once it is\n", kiroPowerCLI, skills)
		return false
	}
	line, err := kiro.InstallPower(ctx, kiroPowerCLI, power)
	if err != nil {
		fmt.Fprintf(w, "warning: couldn't install the %s into Kiro: %v\n", skills, err)
		return false
	}
	fmt.Fprintf(w, "kiro power: %s (%s)\n", line, skills)
	return true
}

// skillNames names a power's skills: "keep skill", "a and b skills",
// "a, b, and c skills".
func skillNames(names []string) string {
	switch len(names) {
	case 0:
		return "skills"
	case 1:
		return names[0] + " skill"
	case 2:
		return names[0] + " and " + names[1] + " skills"
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1] + " skills"
}

// reducerKey is the store object that records the one host that runs the
// reduce on that store, so two machines sharing it don't both propose.
const reducerKey = "learn/reducer"

// initStore opens the configured store for init's bookkeeping. In a dry run
// a missing fs store is reported as absent rather than created, so
// --dry-run changes nothing on disk.
func initStore(ctx context.Context, env *archiveEnv, dryRun bool) (store.Store, error) {
	if dryRun && env.settings.Store.Kind == "fs" {
		if _, err := os.Stat(env.settings.Store.Path); os.IsNotExist(err) {
			return nil, nil
		}
	}
	st, _, err := openStore(ctx, env)
	return st, err
}

// storeReducer reads the host that claimed the reduce on this store, or ""
// when none has.
func storeReducer(ctx context.Context, st store.Store) (string, error) {
	r, err := st.Get(ctx, reducerKey)
	if errors.Is(err, store.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, 1024))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// claimReducer records host as the store's reducer. The store writes only
// absent keys, so the first claim wins and a later one changes nothing.
func claimReducer(ctx context.Context, st store.Store, host string) error {
	err := st.PutIfAbsent(ctx, reducerKey, strings.NewReader(host+"\n"))
	if errors.Is(err, store.ErrExists) {
		return nil
	}
	return err
}

// guiPaths is the PATH a GUI-launched harness gets, which reads no shell
// profile: the system defaults, plus Homebrew's directories on macOS.
func guiPaths(goos string) []string {
	paths := []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	if goos == "darwin" {
		paths = append(paths, "/opt/homebrew/bin", "/usr/local/bin")
	}
	return paths
}

// offGUIPath says when the recall binary at exe isn't reachable from the
// PATH a GUI-launched harness gets, so the session hooks there would never
// find it; empty when it is. A link on one of those paths counts, which is
// how a Homebrew install lands.
func offGUIPath(exe string, paths []string) string {
	dir := filepath.Dir(exe)
	for _, p := range paths {
		if dir == p {
			return ""
		}
		if st, err := os.Stat(filepath.Join(p, filepath.Base(exe))); err == nil && st.Mode().IsRegular() {
			return ""
		}
	}
	return fmt.Sprintf("warning: %s isn't on the PATH a GUI-launched harness gets (%s), so its session hooks won't find recall; "+
		"link the binary into one of those directories", dir, strings.Join(paths, ":"))
}
