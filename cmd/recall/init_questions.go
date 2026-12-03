package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/prompt"
)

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
	q.ch.answers = config.Answers{Reconfigure: f.reconfigure, Home: env.home}
	for _, name := range config.KnownHarnesses {
		if src := config.DefaultSource(name, env.home); src != "" && pathExists(src) {
			q.ch.answers.Detected = append(q.ch.answers.Detected, name)
		}
		if missingCLI(env, name) != "" {
			q.ch.answers.NoCLI = append(q.ch.answers.NoCLI, name)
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
	if config.DefaultAnswers().Store != "fs" {
		def = answerFirst
	}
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
		say("\ninit: %s; nothing changed.\n", stop.msg)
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
	reviews := []string{"branch", "pr"}
	def := slices.Index(reviews, config.DefaultAnswers().Review)
	current := q.env.settings.Learn.Review
	if _, set := q.c.Get("learn.review"); ghErr == nil && current == "pr" && (set || q.f.existing) {
		def = 1 // what this machine already uses
	}
	i, err := q.choose("How do you want to review proposals?", "Each proposal is one commit you can drop before it lands.",
		[]prompt.Option{{Label: "a local branch in each checkout"}, pr}, def)
	if err != nil {
		return err
	}
	q.ch.answers.Review = reviews[i]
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

// askRunner asks which agent runs recall's prompts when more than one is
// enabled once a's plan applies, offering only agents whose CLI is on PATH.
// A learn.runner a file sets stays unless Reconfigure, a's Off turns that
// agent off, or its CLI is missing while another enabled agent's isn't.
// With one agent enabled, it answers without asking, and only to change a
// file's value.
func askRunner(ask *prompt.Prompter, c *config.Config, env *archiveEnv, a *config.Answers) error {
	plan, _ := config.Fresh(c, *a, "")
	s, err := c.With(plan).Settings(env.home, env.settings.Host)
	if err != nil {
		return err
	}
	on := config.KnownEnabled(s.Harnesses)
	opts := make([]prompt.Option, len(on))
	var avail []int
	for i, name := range on {
		opts[i] = prompt.Option{Label: name, Unavailable: missingCLI(env, name)}
		if opts[i].Unavailable == "" {
			avail = append(avail, i)
		}
	}
	if len(avail) == 0 {
		return nil
	}
	v, set := c.Get("learn.runner")
	cur, _ := v.(string)
	replace := set && (slices.Contains(a.Off, cur) || missingCLI(env, cur) != "")
	if set && !a.Reconfigure && !replace {
		return nil
	}
	def := avail[0]
	for _, i := range avail {
		if on[i] == cur {
			def = i
		}
	}
	if len(on) == 1 {
		if set && on[0] != cur {
			a.Runner = on[0]
		}
		return nil
	}
	if ask == nil {
		a.Runner = on[def]
		return nil
	}
	i, err := ask.Choose(runnerQuestion, "Observe, propose, and apply call its CLI; the other agents' sessions are still archived and observed.", opts, def)
	if err != nil {
		return err
	}
	a.Runner = on[i]
	return nil
}

// missingCLI says why a known harness's CLI can't run on this machine, or "";
// with a test runner injected, every CLI counts as present.
func missingCLI(env *archiveEnv, name string) string {
	if env.runner != nil {
		return ""
	}
	bin := config.DefaultCLI(name)
	if bin == "" {
		return ""
	}
	if _, err := exec.LookPath(bin); err != nil {
		return bin + " isn't on PATH"
	}
	return ""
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
		say("\nSee results now? Not offered: %s\n", why)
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
		i, err := choose(proposeNowQuestion, "",
			[]prompt.Option{{Label: "now, right after the report"}, {Label: "at the next sync"}}, 0)
		if err != nil {
			return err
		}
		ch.proposeNow = i == 0
	}
	return nil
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
		return fmt.Errorf("%s isn't signed in; run `gh auth login`, then `recall init --reconfigure`", initGH)
	}
	return nil
}
