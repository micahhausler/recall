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
	"strings"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/recur"
	"github.com/spf13/cobra"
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

func newInitCmd() *cobra.Command {
	var f initFlags
	var join string
	c := &cobra.Command{
		Use:  "init",
		Long: initUsage,
		Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := checkInitFlags(c, &f, join); err != nil {
				return err
			}
			return exit(cmdInit(f))
		},
	}
	fs := c.Flags()
	fs.BoolVar(&f.dryRun, "dry-run", false, "print the summary; change nothing")
	fs.BoolVar(&f.reconfigure, "reconfigure", false, "ask every question again")
	fs.BoolVar(&f.claim, "claim", false, "make this machine the store's proposing machine")
	fs.BoolVar(&f.advanced, "advanced", false, "ask the questions with a default right for nearly everyone")
	fs.StringVar(&join, "join", "", "join the shared store at s3://<bucket>")
	return c
}

func cmdInit(f initFlags) int {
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

// checkInitFlags rejects flags that don't go together and sets the
// --join bucket.
func checkInitFlags(c *cobra.Command, f *initFlags, join string) error {
	if f.claim && (f.advanced || f.reconfigure) {
		return usageError{c, "init --claim asks only about the claim; run it without --advanced and --reconfigure"}
	}
	if join != "" {
		b, ok := strings.CutPrefix(join, "s3://")
		b = strings.TrimSuffix(b, "/")
		if !ok || b == "" || strings.Contains(b, "/") {
			fmt.Fprintf(os.Stderr, "recall: --join takes s3://<bucket>, not %q\n", join)
			return exitCode(2)
		}
		if f.claim {
			fmt.Fprintln(os.Stderr, "recall: --join never takes the claim; join, then run `recall init --claim`")
			return exitCode(2)
		}
		f.joinBucket = b
	}
	return nil
}

// initPrompter is the terminal init asks through, nil with no terminal;
// when ok is false init exits with code.
func initPrompter(f initFlags) (ask *prompt.Prompter, code int, ok bool) {
	interactive := initTerminal()
	if interactive {
		ask = prompt.New(initStdin, os.Stdout, initRaw)
		ask.Asked = initAsked
		ask.Width = stdoutWidth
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
	} else if err := askRunner(r.ask, r.c, r.env, &r.ch.answers); err != nil {
		return initAborted(err), true
	}
	// The agents, runner, and observe model decide what observing costs.
	a := r.ch.answers
	planned, _ := config.Fresh(r.c, a, "")
	agents := slices.ContainsFunc(planned, func(kv config.KV) bool {
		return strings.HasPrefix(kv.Key, "harness.") && strings.HasSuffix(kv.Key, ".enabled")
	})
	if agents || len(a.Off) > 0 || len(a.On) > 0 || (a.Runner != "" && a.Runner != r.env.settings.Learn.Runner) ||
		a.Models["observe"] != "" || a.Efforts["observe"] != "" {
		env, err := plannedEnv(r.c, r.env, planned)
		if err != nil {
			return fail(err), true
		}
		r.env = env
		r.sv = surveySessions(r.ctx, r.env)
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
	return wrapped(os.Stdout, func(w io.Writer) { writeInitSummary(w, sum) })
}

// initConfirmQuestion closes every init; proposeNowQuestion follows
// "See results now?" on the proposing machine; runnerQuestion is asked
// when more than one agent is enabled.
const (
	initConfirmQuestion = "Good to go?"
	proposeNowQuestion  = "Send proposals now, or at the next sync?"
	runnerQuestion      = "Which agent should run recall's prompts?"
)

// confirm asks "Good to go?", unless no terminal asks; when done is true
// init exits with code.
func (r *initRun) confirm() (code int, done bool) {
	fmt.Println()
	if r.ask == nil {
		return 0, false
	}
	ok, err := r.ask.Confirm(initConfirmQuestion, true)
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
			say("init: %s; nothing changed.\n", errText(err))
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
		say("claim: %s is this store's proposing machine, so this machine archives and observes only, and init writes no review or repo keys; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", holder, holder)
	}
	plan, _ := config.Fresh(r.c, r.ch.answers, os.Getenv("PATH"))
	r.plan = keepConfirmedRecur(r.plan, plan)
	if r.pinHost {
		r.plan = append([]config.KV{r.pin}, r.plan...)
	}
	return 0, false
}

// writeConfig writes the plan to the drop-in.
func (r *initRun) writeConfig() error {
	if len(r.plan) > 0 {
		if _, err := config.SetAll(r.base, r.plan); err != nil {
			return err
		}
		say("config: set %d key(s) in %s\n", len(r.plan), tilde(filepath.Join(filepath.Dir(r.base), "config.d", config.SetFile), r.env.home))
	}
	return nil
}

// setUp carries out the written config: store, claim, timer, checks,
// model check, Kiro power, rules, and backfill, then prints the next steps.
func (r *initRun) setUp() int {
	// Reload: the plan may have set keys.
	env, err := initEnv()
	if err != nil {
		return fail(err)
	}
	r.env = env
	if r.ch.s3 != nil {
		if msg := s3Overridden(r.base, env.settings.Store.S3, r.ch.s3, env.home); msg != "" {
			say("%s\n", msg)
			r.ch.proposes, r.ch.proposeNow = false, false
		}
	}
	if err := r.openStore(); err != nil {
		return fail(err)
	}
	r.recordClaim()
	timerErr := r.schedErr
	_, declared := r.env.settings.Recur.Jobs[config.SyncJob]
	switch {
	case timerErr != nil:
		// the summary named the error
	case r.installTimer:
		timerErr = installTimer(r.env)
	case declared:
		say("timer: %s is installed and current; nothing changed\n", config.SyncJob)
	}
	claude := r.warn()
	answered := r.checkModel()
	_ = wrapped(os.Stdout, func(w io.Writer) { initKiroPower(r.ctx, w, r.env.settings) })
	if err := loop.RulesSync(r.ctx, r.env.loop()); errors.Is(err, loop.ErrLocked) {
		say("rules: %s\n", lockNote(r.env))
	} else if err != nil {
		return fail(err)
	}
	observed := answered && initBackfill(r.ctx, r.env, r.ch.window, r.ch.proposes && r.ch.proposeNow)
	printInitNext(r.env, r.ch, claude, observed, timerErr)
	return 0
}

// checkModel sends the runner one test prompt when its CLI is on PATH;
// false means it didn't answer, so init skips the backfill.
func (r *initRun) checkModel() bool {
	cli := config.DefaultCLI(r.env.settings.Learn.Runner)
	if r.env.runner == nil {
		if _, err := exec.LookPath(cli); cli == "" || err != nil {
			return true
		}
	}
	if cli == "" {
		cli = r.env.settings.Learn.Runner
	}
	sent, err := initModelCheck(r.ctx, r.env)
	if err != nil {
		say("warning: %s didn't answer a test prompt (%s); check that %s is signed in and takes learn.observe_model, then run `recall observe`\n",
			cli, scrubOut(firstLine(err)), cli)
		return false
	}
	if sent {
		say("model: %s answered a test prompt\n", cli)
	}
	return true
}

// openStore creates an fs store and says where the store is.
func (r *initRun) openStore() error {
	s := r.env.settings
	switch s.Store.Kind {
	case "fs":
	case "s3":
		say("store: s3://%s\n", s.Store.S3.Bucket)
		return nil
	default:
		say("store: %s, as configured\n", s.Store.Kind)
		return nil
	}
	if _, _, err := openStore(r.ctx, r.env); err != nil {
		return err
	}
	say("store: %s\n", tilde(s.Store.Path, r.env.home))
	return nil
}

// pingRunner sends the runner one test prompt on the observe model; sent
// is false when no prompt went out.
func pingRunner(ctx context.Context, env *archiveEnv) (sent bool, err error) {
	r, err := env.newRunner()
	if err != nil {
		return false, err
	}
	l := env.settings.Learn
	return true, model.Ping(ctx, r, model.Call{Model: l.ObserveModel, Effort: l.ObserveEffort})
}

// initEnv loads the config init works on, initModelCheck sends the
// runner a test prompt, initStdin is where init reads its answers,
// initTerminal says whether a person is there to give them, initRaw puts
// that terminal in raw mode, initScheduler installs the timer, initGH is
// the gh question 2 checks, initGOOS decides whether init pins host, and
// initAsked hears each question; tests swap them.
var (
	initEnv                  = loadArchiveEnv
	initModelCheck           = pingRunner
	initStdin      io.Reader = os.Stdin
	initTerminal             = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	initRaw                  = prompt.Terminal(os.Stdin)
	initScheduler            = recur.ForOS()
	initGH                   = "gh"
	initGOOS                 = runtime.GOOS
	initAsked      func(prompt.Kind, string)
)
