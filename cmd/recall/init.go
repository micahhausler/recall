package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/micahhausler/recall"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/kiro"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/model/runners"
	"github.com/micahhausler/recall/internal/store"
	"golang.org/x/term"
)

const initUsage = `Usage:
  recall init [--dry-run] [--backfill ask|yes|no]

Before it writes anything, init prints one screen: what turns on, what
leaves the machine, redaction, the cost now and per week, the files it
writes, and how to undo it. In a terminal it then asks "Good to go?" and
changes nothing on a no; with no terminal on stdin it goes ahead.
--dry-run prints the screen and changes nothing.

Sets a new machine up with defaults that need nothing else: the store is a
local directory, proposals are reviewed on a local branch, and the plugin's
session hooks run the loop, so there is no bucket, no scheduled job, no git
remote, and no TOML to write by hand.

The session hooks are the default way to run the loop; recur jobs are the
opt-in for a fixed schedule. It only sets keys no config file sets yet,
through the same drop-in ` + "`recall config set`" + ` writes, and it leaves a hook
step off when a recur job's command already runs that step, so nothing runs
twice. The weekly propose turns on only when no other machine is the
store's proposing machine. On a machine that already has config, review
stays on pull requests, the default; init prints the command that moves it
to a local branch. With harness.claude off, each step is a recur job
instead, since Kiro's session-end hook kills the worker it would start;
` + "`recall recur sync`" + ` installs them. With harness.kiro on, it installs the keep
and recall-setup skills into Kiro CLI as a power, from files built into
this binary, so running it again after an upgrade updates them; a missing
or failing kiro-cli is a warning. Safe to run again.

Init then offers to observe the last 30 days of sessions now, showing how
many observe calls that is and what they cost before it asks. On the
store's proposing machine the propose runs right after, rather than a week
later; any other machine observes only. --backfill yes observes without
asking, and --backfill no skips the offer, for scripted installs; with no
input to read, the offer is declined. Nothing else init does calls a model.
`

func cmdInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "print the summary; change nothing")
	backfill := fs.String("backfill", backfillAsk, "observe the last 30 days now: ask, yes, or no")
	fs.Usage = func() { fmt.Fprint(os.Stderr, initUsage) }
	if err := fs.Parse(args); err != nil {
		return 2
	}
	switch *backfill {
	case backfillAsk, backfillYes, backfillNo:
	default:
		fmt.Fprintf(os.Stderr, "recall: init --backfill takes ask, yes, or no\n")
		return 2
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	base := config.DefaultBase(home)
	files, err := config.Files(base)
	if err != nil {
		return fail(err)
	}
	c, err := loadConfig(base)
	if err != nil {
		return fail(err)
	}
	env, err := initEnv()
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	// One machine per store runs the reduce: the first init on a store
	// claims it under learn/reducer, and a later init on another machine
	// sees the claim and leaves hooks.learn_every off. Read only: nothing
	// is written before the confirmation.
	claim, claimErr := "", error(nil)
	if st, err := initStore(ctx, env, true); err != nil {
		claimErr = err
	} else if st != nil {
		claim, claimErr = storeReducer(ctx, st)
	}
	reducer := func() (string, error) {
		if claimErr != nil || claim == env.settings.Host {
			return "", claimErr // this machine's own claim doesn't hold it back
		}
		return claim, nil
	}
	plan, notes := config.Fresh(c, len(files) > 0, env.settings.Host, reducer, os.Getenv("PATH"))
	after, err := c.With(plan).Settings(env.home, env.settings.Host)
	if err != nil {
		return fail(err)
	}
	sum := gatherInitSummary(ctx, env, after, plan, notes, base, claim, *backfill)
	_, sum.runnerSet = c.Get("learn.runner")
	writeInitSummary(os.Stdout, sum)
	if *dryRun {
		return 0
	}
	in := bufio.NewReader(initStdin)
	if initTerminal() {
		fmt.Print("\nGood to go? [Y/n] ")
		line, err := in.ReadString('\n')
		answer := strings.ToLower(strings.TrimSpace(line))
		if err != nil && answer == "" {
			answer = "n" // end of input is not a yes
		}
		if answer != "" && answer != "y" && answer != "yes" {
			fmt.Println("init: nothing changed")
			return 0
		}
	}
	fmt.Println()
	for _, kv := range plan {
		if _, err := config.Set(base, kv.Key, kv.Value); err != nil {
			return fail(err)
		}
	}
	if len(plan) > 0 {
		fmt.Printf("config: set %d key(s) in %s\n", len(plan), tilde(filepath.Join(filepath.Dir(base), "config.d", config.SetFile), env.home))
	}

	// Reload: the plan above may have set keys.
	env, err = initEnv()
	if err != nil {
		return fail(err)
	}
	s := env.settings
	if s.Store.Kind == "fs" {
		if _, _, err := openStore(ctx, env); err != nil {
			return fail(err)
		}
		fmt.Printf("store: %s\n", tilde(s.Store.Path, env.home))
	} else {
		fmt.Printf("store: %s, as configured; the archive-chats skill sets a bucket up\n", s.Store.Kind)
	}
	// This machine runs the reduce, so claim it for the store; the first
	// claim wins, and a re-run on the same host changes nothing.
	if claimsReduce(s, plan) {
		if st, _, err := openStore(ctx, env); err != nil {
			fmt.Printf("warning: couldn't record this host as the store's proposing machine: %v\n", err)
		} else if err := claimReducer(ctx, st, s.Host); err != nil {
			fmt.Printf("warning: couldn't record this host as the store's proposing machine: %v\n", err)
		}
	}
	if bin := config.DefaultCLI(s.Learn.Runner); bin != "" {
		if _, err := exec.LookPath(bin); err != nil {
			fmt.Printf("warning: %s isn't on PATH; observe, propose, and apply run through it\n", bin)
		}
	}
	_, claude := s.Harnesses[config.HarnessClaude]
	if exe, err := os.Executable(); err == nil && claude {
		if msg := offGUIPath(exe, guiPaths(runtime.GOOS)); msg != "" {
			fmt.Println(msg)
		}
	}
	power := initKiroPower(ctx, os.Stdout, s)
	if code := learnRulesSync(ctx, env); code != 0 {
		return code
	}
	backfilled := initBackfill(ctx, env, in, *backfill)
	hooks := s.Hooks.Map || s.Hooks.Archive || s.Hooks.LearnEvery > 0
	fmt.Println("\nNext:")
	switch {
	case !config.HookRunsLoop(s.Harnesses):
		if power {
			fmt.Println("  1. init installed the skills as a Kiro power; rerun recall init after an upgrade to update them.")
			fmt.Println("     Install the recur jobs that run the loop, since no enabled harness's session-end hook can run it:")
		} else {
			fmt.Println("  1. Install the recur jobs that run the loop, since no enabled harness's session-end hook can run it:")
		}
		fmt.Println("       recall recur sync")
	case hooks:
		fmt.Println("  1. Install the plugin, which carries the session hook and the skills:")
		fmt.Println("       claude plugin marketplace add micahhausler/recall && claude plugin install recall@recall")
	default:
		fmt.Println("  1. Your scheduled jobs run the loop, so the session hook has nothing to do (recall recur list).")
	}
	if backfilled {
		fmt.Printf("  2. The last %d days are observed; the session hook observes each session from here on.\n", mapWindowDays)
	} else {
		fmt.Println("  2. See what a first pass over your sessions would cost, then run it:")
		fmt.Printf("       recall observe --since %dd --dry-run\n", mapWindowDays)
		fmt.Printf("       recall observe --since %dd && recall propose\n", mapWindowDays)
	}
	fmt.Printf("  3. Review what it proposes: learn.review is %q (recall proposals).\n", s.Learn.Review)
	if _, err := runners.OpenEditor(s.Learn.Runner); errors.Is(err, model.ErrNoEditor) {
		fmt.Printf("     learn.runner %q %v, so it applies with no tools and recall writes the files it returns.\n", s.Learn.Runner, model.ErrNoEditor)
	}
	return 0
}

// initEnv loads the config init works on, initStdin is where init reads
// its answers, and initTerminal says whether a person is there to give
// them; tests swap all three.
var (
	initEnv                = loadArchiveEnv
	initStdin    io.Reader = os.Stdin
	initTerminal           = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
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
	skills := strings.Join(names, " and ")
	if _, err := exec.LookPath(kiroPowerCLI); err != nil {
		fmt.Fprintf(w, "warning: %s isn't on PATH, so the %s skills aren't installed in Kiro; rerun recall init once it is\n", kiroPowerCLI, skills)
		return false
	}
	line, err := kiro.InstallPower(ctx, kiroPowerCLI, power)
	if err != nil {
		fmt.Fprintf(w, "warning: couldn't install the %s skills into Kiro: %v\n", skills, err)
		return false
	}
	fmt.Fprintf(w, "kiro power: %s (%s)\n", line, skills)
	return true
}

// planned reports whether init's plan sets key.
func planned(plan []config.KV, key string) bool {
	for _, kv := range plan {
		if kv.Key == key {
			return true
		}
	}
	return false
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
