package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const learnUsage = `Usage:
  recall learn map [--since 30d|all] [--limit N] [--idle 6h] [--archives] [--dry-run]
        observe new or changed sessions with learn.observe_model; cached in the store.
        --idle skips a session active more recently than that, so one still
        going isn't observed now and again when it grows.
        --archives also observes archived weeks from the store: other hosts'
        sessions, and this host's own that are no longer on disk; a session
        still on disk is read from disk. By default each host observes its
        own sessions and the proposing machine reads every host's
  recall learn observations [--harness NAME]
        print the cached observations as JSONL
  recall learn candidates
        list the lessons the window's sessions showed, as propose will
        read them: alike observations grouped and counted, no model call
  recall learn report [--since 30d|all]
        say what recall noticed: the lessons the window's sessions repeat,
        with session counts, dates, and your own words, then a report card
        of your rules: broken, followed, or never relevant, with counts;
        no model call
  recall learn rules sync
        reconcile the rule ledger with the bullets in learn.targets and in the
        context files of each learn.repos checkout
  recall learn targets
        list every context file and note a proposal may land in, and its scope
  recall learn age
        report rules the ledger says to reword or retire; exit 1 if any.
        Also lists, as "check", rules earned on a model no recent session
        runs, which the current model may follow unprompted
  recall learn reduce [--out DIR] [--window 365d|all] [--dry-run] [--force]
        fold the window's observations and the ledger into proposals for
        review. The window defaults to learn.retire_days; --window reads
        that many days back, or every observation with all, without
        changing retirement, which always uses learn.retire_days.
        On a machine that isn't the store's proposing machine it refuses,
        since only that machine assigns rule ids; --force runs it anyway,
        saving locally and leaving the store ledger unwritten
  recall learn apply [--from DIR] [--dry-run]
        stage a run's proposals (default: the newest) as edits in fresh
        worktrees, one per repo they touch, and send each changed repo to
        review (learn.review: a pull request or a local branch), one commit
        per proposal so a reviewer can drop one before merging
  recall learn run [--out DIR] [--window 365d|all] [--force]
        rules sync, fold into proposals, then apply: the same step as
        recall propose
  recall learn reducer [--take]
        say which host is this store's proposing machine; --take moves the
        claim to this host, for when that machine is retired, reimaged,
        or renamed
  recall learn reviews
        check what became of applied proposals (merged, closed, pending) and
        list them; propose and apply do the same check first

Observing, proposing, and applying call a model through the harness CLI
(learn.runner: claude, codex, or kiro); --dry-run builds and prints what
would be sent instead. Nothing is written to a live file: apply edits
worktrees, and every change waits for your review.
`

// mapWindowDays is the default map window: `recall observe --since`
// covers this many days unless told otherwise, and `recall init` and each
// sync map back over it.
const mapWindowDays = 30

// mapIdle is observe's default quiet period: a session whose transcript
// changed more recently is skipped, so one picked up again the same day is
// observed once.
const mapIdle = 6 * time.Hour

// learnOpts are the learn steps' flags.
type learnOpts struct {
	since    string
	limit    int
	archives bool
	idle     time.Duration
	out      string
	window   string
	from     string
	dryRun   bool
	force    bool
	take     bool
	harness  string
}

// learnFlags registers on fs the flags the named learn verbs use.
func learnFlags(fs *pflag.FlagSet, name string, verbs ...string) *learnOpts {
	o := &learnOpts{since: fmt.Sprintf("%dd", mapWindowDays)}
	uses := func(want ...string) bool {
		for _, v := range verbs {
			for _, w := range want {
				if v == w {
					return true
				}
			}
		}
		return false
	}
	if uses("map", "report") {
		fs.StringVar(&o.since, "since", o.since, "observe: only sessions with events in this window; report: the window it reports on")
	}
	if uses("map") {
		fs.IntVar(&o.limit, "limit", 0, "observe: at most this many sessions, newest first")
		fs.BoolVar(&o.archives, "archives", false, "observe: also observe other hosts' archived sessions from the store (downloads their weeks)")
		if name == "observe" {
			o.idle = mapIdle
		}
		fs.DurationVar(&o.idle, "idle", o.idle, "observe: skip a session whose transcript changed more recently than this; 0 turns it off")
	}
	if uses("reduce", "run") {
		fs.StringVar(&o.out, "out", "", "reduce, propose: where proposals land (default ~/.local/state/recall/learn/<date>)")
	}
	if uses("reduce", "run") {
		fs.StringVar(&o.window, "window", "", "reduce, propose: days of observations to read, like 365d, or \"all\"; retirement still uses learn.retire_days")
	}
	if uses("apply") {
		fs.StringVar(&o.from, "from", "", "apply: the reduce run to apply (default the newest under ~/.local/state/recall/learn)")
	}
	if uses("map", "reduce", "apply", "run") {
		fs.BoolVar(&o.dryRun, "dry-run", false, "build model inputs and report; call no model")
	}
	if uses("reduce", "run") {
		fs.BoolVar(&o.force, "force", false, "reduce, propose: run on a machine that isn't the store's proposing machine; the store ledger stays unwritten")
	}
	if uses("reducer") {
		fs.BoolVar(&o.take, "take", false, "reducer: move the store's claim to this host")
	}
	if uses("observations") {
		fs.StringVar(&o.harness, "harness", "", "observations: which harness (default the runner's when it is enabled, else the first enabled agent)")
	}
	return o
}

var learnVerbs = []string{"map", "observations", "candidates", "report", "rules-sync", "targets", "age", "reduce", "apply", "reviews", "reducer", "run"}

// newLearnCmd is recall learn: every verb takes every learn flag.
func newLearnCmd() *cobra.Command {
	c := &cobra.Command{
		Use:  "learn",
		Long: learnUsage,
		Args: cobra.ArbitraryArgs,
		RunE: usageOnly,
	}
	o := learnFlags(c.PersistentFlags(), "learn", learnVerbs...)
	verb := func(use, verb string) *cobra.Command {
		return &cobra.Command{
			Use:  use,
			Args: cobra.ArbitraryArgs,
			RunE: func(c *cobra.Command, _ []string) error { return startLearn(c, verb, *o) },
		}
	}
	rules := &cobra.Command{Use: "rules", Args: cobra.ArbitraryArgs, RunE: usageOnly}
	rules.AddCommand(verb("sync", "rules-sync"))
	for _, v := range learnVerbs {
		if v == "rules-sync" {
			c.AddCommand(rules)
			continue
		}
		c.AddCommand(verb(v, v))
	}
	return c
}

// learnCommand is a top-level spelling of one learn verb, with only that
// verb's flags.
func learnCommand(name, verb, usage string) *cobra.Command {
	var o *learnOpts
	c := &cobra.Command{
		Use:  name,
		Long: usage,
		Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error { return startLearn(c, verb, *o) },
	}
	o = learnFlags(c.Flags(), name, verb)
	return c
}

// startLearn checks the flags, then runs one learn verb.
func startLearn(c *cobra.Command, verb string, o learnOpts) error {
	if verb == "run" && o.dryRun {
		return exit(noProposeDryRun())
	}
	if _, err := parseWindow(o.window); err != nil {
		return usageError{c, err.Error()}
	}
	return exit(learnExec(verb, o))
}

// maxWindowDays keeps the cutoff a real date.
const maxWindowDays = 36500

var windowDaysRE = regexp.MustCompile(`^([0-9]+)d$`)

func parseWindow(s string) (loop.Window, error) {
	if s == "" {
		return loop.Window{}, nil
	}
	if s == "all" {
		return loop.Window{All: true}, nil
	}
	if m := windowDaysRE.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n > maxWindowDays {
			return loop.Window{}, fmt.Errorf("--window %q: at most %dd; --window all reads every observation", s, maxWindowDays)
		}
		if n > 0 {
			return loop.Window{Days: n}, nil
		}
	}
	return loop.Window{}, fmt.Errorf("--window %q: want a day count like 365d, or all", s)
}

func noProposeDryRun() int {
	fmt.Fprintln(os.Stderr, "recall: propose has no --dry-run; use recall learn reduce --dry-run, then recall learn apply --dry-run")
	return 2
}

const observeUsage = `Usage:
  recall observe [--since 30d|all] [--limit N] [--idle 6h] [--archives] [--dry-run]
        observe new or changed sessions with learn.observe_model; cached in the store.
        --idle skips a session active more recently than that, 6h by
        default; --idle 0 turns it off.
        --archives also observes archived weeks from the store.
        The same step as recall learn map.
`

const proposeUsage = `Usage:
  recall propose [--out DIR] [--window 365d|all] [--force]
        sync the rules, fold the window's observations into proposals, and
        send them for review. The window defaults to learn.retire_days;
        --window reads that many days back, or every observation with all.
        --force runs on a machine that isn't the store's proposing machine,
        leaving the store ledger unwritten.
        The same step as recall learn run.
`

const proposalsUsage = `Usage:
  recall proposals
        check what became of sent proposals (merged, closed, pending) and
        list them. The same step as recall learn reviews.
`

const reportUsage = `Usage:
  recall report [--since 30d|all]
        say what recall noticed: the lessons the window's sessions repeat,
        then a report card of your rules; no model call.
        The same step as recall learn report.
`

func newObserveCmd() *cobra.Command   { return learnCommand("observe", "map", observeUsage) }
func newProposeCmd() *cobra.Command   { return learnCommand("propose", "run", proposeUsage) }
func newProposalsCmd() *cobra.Command { return learnCommand("proposals", "reviews", proposalsUsage) }
func newReportCmd() *cobra.Command    { return learnCommand("report", "report", reportUsage) }

// learnExec runs one learn verb; tests swap it to see what a spelling
// reaches.
var learnExec = execLearn

func execLearn(cmd string, o learnOpts) int {
	env, err := loadArchiveEnv()
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	runner, err := env.newRunner()
	if err != nil {
		return fail(err)
	}

	switch cmd {
	case "map":
		return learnMap(ctx, env, runner, o.since, o.limit, o.dryRun, o.archives, o.idle)
	case "observations":
		name := o.harness
		if name == "" {
			name = env.settings.Learn.Runner
			if _, on := env.settings.Harnesses[name]; !on {
				name = config.PrimaryHarness(env.settings.Harnesses)
			}
		}
		return learnObservations(ctx, env, name)
	case "candidates":
		return learnCandidates(ctx, env)
	case "report":
		return learnReport(ctx, env, o.since, 0)
	case "rules-sync":
		return learnRulesSync(ctx, env)
	case "targets":
		return learnTargets(ctx, env)
	case "age":
		return learnAge(env)
	case "reduce":
		w, _ := parseWindow(o.window)
		return learnReduce(ctx, env, runner, o.out, o.dryRun, w, o.force)
	case "apply":
		return learnApply(ctx, env, o.from, o.dryRun)
	case "reviews":
		return learnReviews(ctx, env)
	case "reducer":
		return learnReducer(ctx, env, o.take)
	case "run":
		w, _ := parseWindow(o.window)
		code, _ := learnRun(ctx, env, runner, o.out, w, o.force)
		return code
	default:
		fmt.Fprint(os.Stderr, learnUsage)
		return 2
	}
}

func learnTargets(ctx context.Context, env *archiveEnv) int {
	repos, err := loop.Repos(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	for _, t := range env.settings.Learn.Targets {
		fmt.Printf("%-9s  %s\n", "global", tilde(t, env.home))
	}
	for _, repo := range repos {
		kind := "repo"
		if repo.RepoNote {
			kind = "repo note"
		}
		name := repo.Name(env.home)
		for _, f := range repo.Files {
			note := ""
			switch {
			case f.New:
				note = "  (doesn't exist yet)"
			case len(f.Globs) > 0:
				note = "  (paths: " + fmt.Sprint(f.Globs) + ")"
			}
			fmt.Printf("%-9s  %s%s  [%s]\n", kind, tilde(f.Path, env.home), note, name)
		}
	}
	if dir := loop.RepoNotesDir(env.settings); dir != "" {
		fmt.Printf("%-9s  %s  (new repo notes go here, one file per repo)\n", "notes", tilde(dir, env.home)+string(filepath.Separator))
	} else {
		fmt.Printf("%-9s  off (learn.repo_notes)\n", "notes")
	}
	return 0
}

// learnMap maps the window's sessions and reads the evidence sources.
func learnMap(ctx context.Context, env *archiveEnv, runner model.Runner, since string, limit int, dryRun, fromArchives bool,
	idle time.Duration) int {
	cutoff, err := parseSince(since, env.clk.Now())
	if err != nil {
		return fail(err)
	}
	p, err := loop.PlanObserve(ctx, env.loop(), loop.ObserveOptions{Runner: runner, Since: cutoff, Limit: limit, Idle: idle, Archives: fromArchives})
	if err != nil {
		return fail(err)
	}
	if dryRun {
		res := p.DryRun(ctx)
		if n := res.Observed + res.Judged; n > 0 {
			fmt.Printf("observe --dry-run: %s\n", mapEstimate(env.settings, n, res.Chars, loadedContextChars(env.settings.Learn.Runner, env.home)))
		}
		return 0
	}
	res, err := p.Execute(ctx, nil)
	if err != nil {
		return fail(err)
	}
	if res.Failed > 0 {
		return 1
	}
	return 0
}

// mapCallSeconds is about how long one headless map call takes.
const mapCallSeconds = 10

// mapEstimate says about what n map calls cost and how long they take at
// learn.observe_workers at once, at the prices in internal/config/prices.json,
// or in input tokens alone where the table has no price. chars is the input the
// calls send in all; contextChars is the context file the runner's CLI
// loads into each call, beside its own system prompt.
func mapEstimate(s *config.Settings, n, chars, contextChars int) string {
	workers := max(s.Learn.ObserveWorkers, 1)
	minutes := max((n+workers-1)/workers*mapCallSeconds/60, 1)
	perCall := contextChars + config.CLIPromptTokens(s.Learn.Runner)*config.CharsPerToken
	tokens := (chars + n*perCall) / config.CharsPerToken
	price, ok := config.Prices().Lookup(s.Learn.Runner, s.Learn.ObserveModel)
	if !ok {
		return fmt.Sprintf("%d observe call(s), about %s input tokens on %s (%s) and %d minute(s) at %d at a time",
			n, roundTokens(tokens), s.Learn.ObserveModel, config.Prices().NoPrice(s.Learn.Runner, s.Learn.ObserveModel), minutes, workers)
	}
	asOf := ""
	if d := config.Prices().Checked(s.Learn.Runner, s.Learn.ObserveModel); d != "" {
		asOf = ", prices as of " + d
	}
	cost, unit := price.Cost(n, chars+n*perCall)
	if unit != "" {
		return fmt.Sprintf("%d observe call(s), about %.1f %s (%.1f %s each on %s%s) and %d minute(s) at %d at a time",
			n, cost, unit, price.CreditsPerCall, unit, s.Learn.ObserveModel, asOf, minutes, workers)
	}
	return fmt.Sprintf("%d observe call(s), about $%.2f (about %s input tokens on %s at $%g in and $%g out per million%s) and %d minute(s) at %d at a time",
		n, cost, roundTokens(tokens), s.Learn.ObserveModel, price.InputUSDPerMTok, price.OutputUSDPerMTok, asOf, minutes, workers)
}

// loadedContextChars is the characters of the context file the runner's
// CLI loads into every call (its DefaultTarget); 0 when there is none.
func loadedContextChars(runner, home string) int {
	path := config.DefaultTarget(runner, home)
	if path == "" {
		return 0
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return utf8.RuneCount(b)
}

// roundTokens prints a token count to two significant figures, like 150k.
func roundTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func learnObservations(ctx context.Context, env *archiveEnv, harnessName string) int {
	st, pending, err := loop.ObserveStore(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	window, err := learn.ListObservations(ctx, st, harnessName)
	if err != nil {
		return fail(err)
	}
	warnRemote(pending)
	for _, so := range window {
		if err := printJSON(so); err != nil {
			return fail(err)
		}
	}
	return 0
}

func learnRulesSync(ctx context.Context, env *archiveEnv) int {
	if err := loop.RulesSync(ctx, env.loop()); err != nil {
		return failStep(env, err)
	}
	return 0
}

// failStep is fail, naming the lock for a step a sync holds it against.
func failStep(env *archiveEnv, err error) int {
	var held *loop.LockedError
	if errors.As(err, &held) {
		fmt.Fprintf(os.Stderr, "recall: another recall run holds %s; try again when it finishes\n", tilde(held.Lock, env.home))
		return 2
	}
	return fail(err)
}

func learnAge(env *archiveEnv) int {
	ctx := context.Background()
	st, err := loop.CachedStore(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	ledger, window, err := loop.LedgerAndHits(ctx, env.loop(), st, false)
	if err != nil {
		return fail(err)
	}
	aging := ledger.Age(env.clk.Now(), env.settings.Learn.RetireDays)
	for _, r := range aging.Reword {
		fmt.Printf("reword %s (last violated %s): %s\n", r.ID, r.LastViolated, r.Text)
	}
	for _, r := range aging.Retire {
		fmt.Printf("retire %s (no relevance in %d days): %s\n", r.ID, env.settings.Learn.RetireDays, r.Text)
	}
	// Rules earned on a model no recent session runs: worth a trial
	// without them, and never a reason to exit nonzero. The ablation picks
	// outgrown rules with the same cutoff.
	for _, r := range ledger.Outgrown(learn.WindowModels(window, env.clk.Now())) {
		fmt.Printf("check %s (earned on %s, which no session in the last %d days ran): %s\n",
			r.ID, strings.Join(r.Models, ", "), learn.RecentModelDays, r.Text)
	}
	if len(aging.Reword)+len(aging.Retire) > 0 {
		return 1
	}
	fmt.Println("recall learn age: every rule has earned its place")
	return 0
}

// learnStateRoot is where reduce runs land, one dated directory each.
func learnStateRoot(env *archiveEnv) string {
	return loop.RunRoot(env.home)
}

// learnCandidates prints the candidates as the reduce would read them. It
// saves nothing but the local copy of the objects it reads, so new
// candidates get their ids when a reduce runs.
func learnCandidates(ctx context.Context, env *archiveEnv) int {
	text, err := loop.Candidates(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	fmt.Print(text)
	return 0
}

// learnReport prints what recall noticed over since and the rule report
// card, from the observations, rule hits, and ledgers it already stores; limit caps the findings shown (0 for all).
func learnReport(ctx context.Context, env *archiveEnv, since string, limit int) int {
	r, err := buildReport(ctx, env, since)
	if err != nil {
		return fail(err)
	}
	_ = wrapped(os.Stdout, func(w io.Writer) { r.Write(w, limit) })
	return 0
}

// buildReport reads what a report over since needs.
func buildReport(ctx context.Context, env *archiveEnv, since string) (learn.Report, error) {
	cutoff, err := parseSince(since, env.clk.Now())
	if err != nil {
		return learn.Report{}, err
	}
	return loop.BuildReport(ctx, env.loop(), cutoff)
}

// learnReducer prints or moves the store's reduce claim. Without --take it
// says which host holds the claim; --take overwrites the claim with this
// host, for when the holder is retired, reimaged, or renamed, and this
// host's next reduce then publishes the ledger normally.
func learnReducer(ctx context.Context, env *archiveEnv, take bool) int {
	st, _, err := openStore(ctx, env)
	if err != nil {
		return fail(err)
	}
	claim, err := loop.ReadClaim(ctx, st)
	if err != nil {
		return fail(err)
	}
	host := env.settings.Host
	if !take {
		switch claim {
		case "":
			fmt.Println("reducer: unclaimed; the first `recall init` or `recall learn reduce` on this store claims it")
		case host:
			fmt.Printf("reducer: %s (this machine)\n", claim)
		default:
			fmt.Printf("reducer: %s; this machine is %s\n", claim, host)
			fmt.Printf("if %s is gone, `recall init --claim` moves the claim here\n", claim)
		}
		return 0
	}
	if claim == host {
		fmt.Printf("reducer: already %s (this machine)\n", host)
		return 0
	}
	if err := loop.MoveClaim(ctx, st, host); err != nil {
		return fail(err)
	}
	if claim == "" {
		fmt.Printf("reducer: claimed this store for %s\n", host)
	} else {
		fmt.Printf("reducer: took the claim over from %s; %s runs the reduce and writes the store ledger now\n", claim, host)
	}
	return 0
}

func learnReduce(ctx context.Context, env *archiveEnv, runner model.Runner, outDir string, dryRun bool, w loop.Window, force bool) int {
	if _, _, err := reduce(ctx, env, runner, outDir, dryRun, w, force); err != nil {
		return failStep(env, err)
	}
	return 0
}

// reduce runs the reduce into outDir and returns that directory; a dry run
// prints the input and returns "". read reports whether the reduce had any
// candidates to read.
func reduce(ctx context.Context, env *archiveEnv, runner model.Runner, outDir string, dryRun bool, w loop.Window, force bool) (dir string, read bool, err error) {
	res, err := loop.Reduce(ctx, env.loop(), loop.ReduceOptions{Runner: runner, OutDir: outDir, Window: w, DryRun: dryRun, Force: force})
	if err != nil {
		return "", false, err
	}
	if dryRun {
		fmt.Print(res.Input)
	}
	return res.Dir, res.Read, nil
}

func learnApply(ctx context.Context, env *archiveEnv, dir string, dryRun bool) int {
	if dir == "" {
		latest, err := loop.LatestRun(learnStateRoot(env))
		if err != nil {
			return fail(err)
		}
		dir = latest
	}
	code, _ := applyRun(ctx, env, dir, dryRun)
	return code
}

// applyRun applies one reduce run; done is ApplyResult.Done.
func applyRun(ctx context.Context, env *archiveEnv, dir string, dryRun bool) (code int, done bool) {
	res, err := loop.Apply(ctx, env.loop(), dir, dryRun)
	if err != nil {
		return failStep(env, err), false
	}
	if dryRun && !res.Already {
		fmt.Printf("\n%s", res.Input)
	}
	return 0, res.Done
}

func learnReviews(ctx context.Context, env *archiveEnv) int {
	reviews, err := loop.Reviews(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	if len(reviews) == 0 {
		fmt.Println("proposals: none yet; recall propose records what it sends for review")
		return 0
	}
	for _, rv := range reviews {
		when := "since " + rv.Proposed
		if rv.Verdict != review.Pending {
			when = rv.Decided
		}
		rv.Repo = tilde(rv.Repo, env.home)
		fmt.Printf("%-7s %s  %s: %s  (%s)\n", rv.Verdict, when, rv.Kind, rv.Title, rv.Place())
	}
	return 0
}

// learnRun is Run; done reports a settled period.
func learnRun(ctx context.Context, env *archiveEnv, runner model.Runner, outDir string, w loop.Window, force bool) (code int, done bool) {
	res, err := loop.Run(ctx, env.loop(), loop.ReduceOptions{Runner: runner, OutDir: outDir, Window: w, Force: force})
	if err != nil {
		return failStep(env, err), false
	}
	return 0, res.Done
}

func printJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}
