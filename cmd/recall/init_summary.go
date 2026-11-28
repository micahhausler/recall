package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/micahhausler/recall"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/kiro"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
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
	// proposes: this machine proposes once init is done.
	proposes bool
	// runnerSet: a config file sets learn.runner.
	runnerSet bool
	contexts  []initContext
	sessions  sessionEstimate
	backfill  string
	// kiroSkills names the skills init installs into Kiro; "" for none.
	kiroSkills string
	// contextChars is the context file the runner's CLI loads into each call.
	contextChars int
	stateExists  bool
	ledgerExists bool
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
	base, claim, backfill string) *initSummary {
	sum := &initSummary{home: env.home, s: after, plan: plan, notes: notes, claim: claim, backfill: backfill,
		setFile: filepath.Join(filepath.Dir(base), "config.d", config.SetFile)}
	sum.setFileExists = pathExists(sum.setFile)
	sum.stateExists = pathExists(hookStateDir(env))
	sum.ledgerExists = pathExists(config.LedgerPath(env.home))
	if after.Store.Kind == "fs" {
		sum.storeNew = !pathExists(after.Store.Path)
	}
	foreign := claim != "" && claim != after.Host
	sum.newClaim = claim == "" && claimsReduce(after, plan)
	sum.proposes = !foreign && ((after.Hooks.LearnEvery > 0 && config.HookRunsLoop(after.Harnesses)) || after.Recur.Covers(config.StepLearn))
	for _, target := range after.Learn.Targets {
		root, _ := review.RepoRoot(ctx, target)
		sum.contexts = append(sum.contexts, initContext{path: target, root: root})
	}
	if _, on := after.Harnesses[config.HarnessKiro]; on {
		if names, err := kiro.PowerSkills(recall.KiroPower()); err == nil {
			sum.kiroSkills = strings.Join(names, " and ")
		}
	}
	sum.sessions = estimateSessions(ctx, env)
	sum.contextChars = loadedContextChars(after.Learn.Runner, env.home)
	return sum
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// claimsReduce reports whether init claims the store for this machine.
func claimsReduce(s *config.Settings, plan []config.KV) bool {
	return (s.Hooks.LearnEvery > 0 && !s.Recur.Covers(config.StepLearn)) || planned(plan, "recur.jobs.recall-learn.command")
}

// estimateSessions counts the last mapWindowDays of sessions and the
// observe calls they need, reading the store and the ledger without writing either.
func estimateSessions(ctx context.Context, env *archiveEnv) sessionEstimate {
	runner, err := env.newRunner()
	if err != nil {
		return sessionEstimate{err: err}
	}
	p, err := planMapFrom(ctx, env, func() (store.Store, *store.Pending, *learn.Ledger, error) {
		st, err := initStore(ctx, env, true)
		if err != nil {
			return nil, nil, nil, err
		}
		if st == nil {
			return store.NewMem(), nil, &learn.Ledger{}, nil
		}
		// Observations waiting to upload count as observed; read them only
		// where they already are.
		var pending *store.Pending
		pendingDir, uploaded := config.PendingDir(env.home), config.UploadedDir(env.home)
		if env.settings.Store.Kind != "fs" && pathExists(pendingDir) && pathExists(uploaded) {
			if pending, err = store.NewPending(pendingDir, uploaded, st); err != nil {
				return nil, nil, nil, err
			}
			st = pending
		}
		ledger, _, err := learn.LoadStoreLedger(ctx, st)
		if err == nil && ledger == nil {
			ledger, err = learn.LoadLedger(config.LedgerPath(env.home))
		}
		return st, pending, ledger, err
	}, runner, fmt.Sprintf("%dd", mapWindowDays), 0, false, 0)
	if err != nil {
		return sessionEstimate{err: err}
	}
	var e sessionEstimate
	for _, j := range p.jobs {
		owned, chars, err := j.m.Owned(ctx, j.harness, j.session, j.evs)
		if err != nil || !owned {
			continue
		}
		e.owned++
		e.ownedChars += chars
	}
	e.observe, e.judge, e.chars = p.calls(ctx)
	return e
}

// writeInitSummary prints the summary screen to w, and only to w.
func writeInitSummary(w io.Writer, sum *initSummary) {
	s, home := sum.s, sum.home
	t := func(path string) string { return tilde(path, home) }
	cli := config.DefaultCLI(s.Learn.Runner)
	if cli == "" {
		cli = s.Learn.Runner
	}
	storeName := t(s.Store.Path) + "/"
	if s.Store.Kind == "s3" {
		storeName = "s3://" + s.Store.S3.Bucket + "/"
	}
	claimKey := storeName + reducerKey
	state := t(hookStateDir(&archiveEnv{home: home})) + "/"
	est := sum.sessions
	calls := est.observe + est.judge
	observesNow := sum.backfill != backfillNo && est.err == nil && calls > 0
	observes := (s.Hooks.Map && config.HookRunsLoop(s.Harnesses)) || s.Recur.Covers(config.StepMap)
	foreign := sum.claim != "" && sum.claim != s.Host

	fmt.Fprintf(w, "recall init on %s\n", s.Host)

	fmt.Fprintln(w, "\nTurns on:")
	on := 0
	for _, kv := range sum.plan {
		if strings.HasSuffix(kv.Key, ".command") || kv.Key == "recur.env" {
			continue
		}
		fmt.Fprintf(w, "  - %s\n", kv.Why)
		on++
	}
	if on == 0 {
		fmt.Fprintln(w, "  - nothing new; every key init would choose is already set")
	}
	if planned(sum.plan, "recur.jobs.recall-map.command") || planned(sum.plan, "recur.jobs.recall-archive.command") {
		fmt.Fprintln(w, "  - the recur jobs run once `recall recur sync` installs them; init doesn't install them")
	}
	switch {
	case foreign:
		fmt.Fprintf(w, "  - %s is this store's proposing machine; this machine observes and archives only\n", sum.claim)
	case sum.newClaim:
		fmt.Fprintln(w, "  - this machine becomes the store's proposing machine; any other machine only uploads its sessions")
	case sum.proposes:
		fmt.Fprintln(w, "  - this machine stays the store's proposing machine")
	}
	for _, note := range sum.notes {
		fmt.Fprintf(w, "  - kept: %s\n", note)
	}
	if r := s.Learn.Runner; r != "" {
		how := "learn.runner's default for the enabled harnesses"
		if sum.runnerSet {
			how = "as configured"
		}
		fmt.Fprintf(w, "  - runner: %s, %s; observe, propose, and apply call %s\n", r, how, cli)
	}

	fmt.Fprintln(w, "\nLeaves this machine:")
	if observes || observesNow {
		how := "unredacted"
		if s.Archive.Redact {
			how = "redacted"
		}
		fmt.Fprintf(w, "  - each session observed sends its full text, %s, to the model through %s\n", how, cli)
	}
	if sum.proposes {
		fmt.Fprintf(w, "  - each proposal sends the stored observations and your context files to the model through %s\n", cli)
	}
	if s.Store.Kind == "s3" {
		profile := "profile " + s.Store.S3.Profile
		if s.Store.S3.Profile == "" {
			profile = "the default credential chain"
		}
		fmt.Fprintf(w, "  - archives and observations go to %s, with %s\n", storeName, profile)
	}
	if sum.proposes && s.Learn.Review == "pr" {
		fmt.Fprintln(w, "  - proposals go up as pull requests to each repo's remote")
	}
	if s.Store.Kind == "fs" {
		fmt.Fprintf(w, "  - not the store: it is the local directory %s\n", storeName)
	}

	if s.Archive.Redact {
		fmt.Fprintln(w, "\nRedaction: on. Secret-shaped text (cloud and API keys, private key blocks, credential headers, JWTs,")
		fmt.Fprintln(w, "  and passwords in URLs, flags, and assignments) becomes [REDACTED:<kind>] in weekly archives,")
		fmt.Fprintln(w, "  stored observations, and the session text sent to the model; a secret in any other shape gets")
		fmt.Fprintln(w, "  through. Turn it off: recall config set archive-chats.redact false")
	} else {
		fmt.Fprintln(w, "\nRedaction: off (archive-chats.redact = false); weekly archives, stored observations, and the")
		fmt.Fprintln(w, "  session text sent to the model keep secret-shaped text as it is.")
	}

	fmt.Fprintln(w, "\nCost:")
	switch {
	case est.err != nil:
		fmt.Fprintf(w, "  - now: couldn't count the sessions on disk: %v\n", est.err)
	case calls == 0:
		fmt.Fprintf(w, "  - now: nothing from the last %d days needs observing\n", mapWindowDays)
	default:
		then := "init asks before it runs them"
		switch sum.backfill {
		case backfillYes:
			then = "init runs them once you confirm"
		case backfillNo:
			then = "--backfill no leaves them for later"
		}
		fmt.Fprintf(w, "  - now: %d session(s) from the last %d days to observe and %d to judge against your rules: %s; %s\n",
			est.observe, mapWindowDays, est.judge, mapEstimate(s, calls, est.chars, sum.contextChars), then)
	}
	weekly := (est.owned*7 + mapWindowDays - 1) / mapWindowDays
	switch {
	case !observes && !sum.proposes:
		fmt.Fprintln(w, "  - per week: nothing runs on its own")
	case !observes:
		fmt.Fprintln(w, "  - per week: no observe calls")
	case est.err != nil || weekly == 0:
		fmt.Fprintf(w, "  - per week: one observe call per session you type into; no session in the last %d days to price from\n", mapWindowDays)
	default:
		fmt.Fprintf(w, "  - per week: about %d session(s) at your last %d days' pace: %s\n", weekly, mapWindowDays,
			mapEstimate(s, weekly, est.ownedChars*weekly/est.owned, sum.contextChars))
	}
	if sum.proposes {
		fmt.Fprintln(w, "  - per week, on this machine: one propose and one apply model call")
	}

	if len(sum.contexts) > 0 {
		fmt.Fprintln(w, "\nContext files:")
	}
	for _, c := range sum.contexts {
		if c.root != "" {
			fmt.Fprintf(w, "  - %s: in the git checkout %s\n", t(c.path), t(c.root))
		} else {
			fmt.Fprintf(w, "  - %s: not in a git checkout, and review needs one; fix: git init %s\n", t(c.path), t(filepath.Dir(c.path)))
		}
	}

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
	if sum.newClaim {
		fmt.Fprintf(w, "  - %s: names this machine as the store's proposing machine\n", claimKey)
	}
	fmt.Fprintf(w, "  - %s: the rules in your context files\n", t(config.LedgerPath(home)))
	if sum.kiroSkills != "" {
		fmt.Fprintf(w, "  - Kiro CLI's powers: the %s skills, through %s powers install\n", sum.kiroSkills, kiroPowerCLI)
	}
	if observesNow {
		fmt.Fprintf(w, "  - if you observe now: observations in %s, and state in %s\n", storeName, state)
		if sum.proposes {
			var roots []string
			for _, c := range sum.contexts {
				if c.root != "" && !containsString(roots, t(c.root)) {
					roots = append(roots, t(c.root))
				}
			}
			for _, root := range roots {
				fmt.Fprintf(w, "  - if you observe now: %s/.git/: a review branch with the proposals\n", root)
			}
		}
	}

	fmt.Fprintln(w, "\nUndo:")
	if len(sum.plan) > 0 {
		if sum.setFileExists {
			fmt.Fprintf(w, "  - remove the keys above from %s\n", t(sum.setFile))
		} else {
			fmt.Fprintf(w, "  - rm %s\n", t(sum.setFile))
		}
	}
	var dirs []string
	if s.Store.Kind == "fs" && sum.storeNew {
		dirs = append(dirs, t(s.Store.Path))
	}
	if !sum.stateExists {
		dirs = append(dirs, strings.TrimSuffix(state, "/"))
	} else if !sum.ledgerExists {
		fmt.Fprintf(w, "  - rm %s\n", t(config.LedgerPath(home)))
	}
	if len(dirs) > 0 {
		fmt.Fprintf(w, "  - rm -r %s\n", strings.Join(dirs, " "))
	}
	if sum.newClaim && !(s.Store.Kind == "fs" && sum.storeNew) {
		fmt.Fprintf(w, "  - delete %s\n", claimKey)
	}
	if sum.kiroSkills != "" {
		fmt.Fprintf(w, "  - %s powers uninstall recall\n", kiroPowerCLI)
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
