package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/recur"
)

// initGitHubApp is the credential command --advanced offers; tests swap it.
var initGitHubApp = "recall-github-app"

// askAdvanced asks --advanced's questions into ch's answers, after the
// plain ones; a key a file sets is skipped unless reconfigure.
func askAdvanced(ctx context.Context, ask *prompt.Prompter, c *config.Config, env *archiveEnv, ch *initChoice, reconfigure bool) error {
	q := &advancedQuestions{ctx: ctx, ask: ask, c: c, env: env, ch: ch, reconfigure: reconfigure}
	if err := q.askAgents(); err != nil {
		return err
	}
	if err := askRunner(ask, c, env, &ch.answers); err != nil {
		return err
	}
	// The runner and its defaults follow the agents left enabled and the runner answer.
	plan, _ := config.Fresh(c, ch.answers, "")
	after, err := c.With(plan).Settings(env.home, env.settings.Host)
	if err != nil {
		return err
	}
	for _, step := range []func(*config.Settings) error{q.askBot, q.askAssignees, q.askRedact, q.askModels, q.askCheck, q.askSchedule} {
		if err := step(after); err != nil {
			return err
		}
	}
	return nil
}

// advancedQuestions is askAdvanced's state.
type advancedQuestions struct {
	ctx         context.Context
	ask         *prompt.Prompter
	c           *config.Config
	env         *archiveEnv
	ch          *initChoice
	reconfigure bool
}

// renamedValue is the value the highest-ranked file sets under key's old
// name when it outranks every file that sets key, so Enter keeps it; cur
// otherwise.
func (q *advancedQuestions) renamedValue(key, cur string) string {
	floor := -1
	if o, set := q.c.Origin(key); set {
		floor = rank(q.c.Base, o.File)
	}
	value, top := cur, floor
	for _, w := range q.c.Warnings() {
		v, ok := w.Value.(string)
		if r := rank(q.c.Base, w.Origin.File); ok && w.RenamedTo == key && r > top {
			value, top = v, r
		}
	}
	return value
}

// unset: no file sets key, or init asks again anyway.
func (q *advancedQuestions) unset(key string) bool {
	_, ok := q.c.Get(key)
	return !ok || q.reconfigure
}

func (q *advancedQuestions) choose(question, help string, opts []prompt.Option, def int) (int, error) {
	if q.ask == nil {
		return def, nil
	}
	return q.ask.Choose(question, help, opts, def)
}

func (q *advancedQuestions) text(question, help, def string, check func(string) error) (string, error) {
	if q.ask == nil {
		return def, nil
	}
	return q.ask.Ask(question, help, def, check)
}

// askAgents asks which detected agents stay on.
func (q *advancedQuestions) askAgents() error {
	a := &q.ch.answers
	var items []prompt.Item
	var names []string
	for _, name := range a.Detected {
		key := "harness." + name + ".enabled"
		if q.unset(key) {
			// An agent no file turns off is on once init is done.
			_, on := q.env.settings.Harnesses[name]
			_, set := q.c.Get(key)
			items = append(items, prompt.Item{Label: name, Checked: on || !set})
			names = append(names, name)
		}
	}
	if len(items) == 0 || q.ask == nil {
		return nil
	}
	picked, err := q.ask.Pick("Which agents should recall archive and observe?",
		"Each found sessions on disk. Space unchecks one, Enter confirms.", items)
	if err != nil {
		return err
	}
	for i, name := range names {
		if slices.Contains(picked, i) {
			a.On = append(a.On, name)
		} else {
			a.Off = append(a.Off, name)
		}
	}
	return nil
}

// reviewsPR: this machine proposes, as pull requests.
func (q *advancedQuestions) reviewsPR() bool {
	review := q.ch.answers.Review
	if review == "" {
		review = q.env.settings.Learn.Review
	}
	return q.ch.proposes && review == "pr"
}

// askBot asks whether a GitHub App opens the pull requests.
func (q *advancedQuestions) askBot(*config.Settings) error {
	if !q.reviewsPR() || !q.unset("review.credentials.command") {
		return nil
	}
	bot := prompt.Option{Label: "yes, through `" + initGitHubApp + " token`"}
	def, help := 0, "A GitHub App opens recall's pull requests instead of your gh login; docs/github-app.md sets the App up."
	if _, err := exec.LookPath(initGitHubApp); err != nil {
		why := initGitHubApp + " isn't on PATH"
		bot.Unavailable = why
		def = 1
		help = why + "; brew install --cask recall-github-app installs it, then recall init --advanced --reconfigure asks again."
	}
	i, err := q.choose("Open pull requests as a bot?", help, []prompt.Option{bot, {Label: "no, as your gh login"}}, def)
	if err != nil {
		return err
	}
	if i == 0 {
		q.ch.answers.Credentials = []string{initGitHubApp, "token"}
	}
	return nil
}

// askAssignees asks who each pull request is assigned to.
func (q *advancedQuestions) askAssignees(*config.Settings) error {
	if !q.reviewsPR() || !q.unset("review.assignees") {
		return nil
	}
	login, help := "", "Separate several logins with commas; Enter for none."
	if q.ask != nil {
		var err error
		if login, err = ghLogin(q.ctx); err != nil {
			help = "No default: " + err.Error() + ". " + help
		} else {
			help = "Separate several logins with commas; Enter for " + login + ", or none for no assignee."
		}
	}
	ans, err := q.text("Assign pull requests to?", help, login, func(s string) error {
		for _, l := range splitLogins(s) {
			if strings.ContainsAny(l, " \t@") {
				return fmt.Errorf("%q isn't a login; write it bare, like you", l)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if ans != "none" {
		q.ch.answers.Assignees = splitLogins(ans)
	}
	return nil
}

// askRedact asks whether to turn redaction off.
func (q *advancedQuestions) askRedact(after *config.Settings) error {
	if !q.unset("archive-chats.redact") || !after.Archive.Redact {
		return nil
	}
	i, err := q.choose("Turn redaction off?", "Redaction replaces secret-shaped text in archives, observations, and what the model sees.",
		[]prompt.Option{{Label: "no, keep it on"}, {Label: "yes, keep secret-shaped text as it is"}}, 0)
	if err != nil {
		return err
	}
	q.ch.answers.RedactOff = i == 1
	return nil
}

// askModels asks each step's model and effort; only observe's when this
// machine doesn't propose.
func (q *advancedQuestions) askModels(after *config.Settings) error {
	a := &q.ch.answers
	runner := after.Learn.Runner
	levels := config.Efforts(runner)
	models := map[string]string{"observe": after.Learn.ObserveModel, "propose": after.Learn.ProposeModel, "apply": after.Learn.ApplyModel}
	efforts := map[string]string{"observe": after.Learn.ObserveEffort, "propose": after.Learn.ProposeEffort, "apply": after.Learn.ApplyEffort}
	a.Models, a.Efforts = map[string]string{}, map[string]string{}
	for _, step := range config.Steps {
		if step != "observe" && !q.ch.proposes {
			continue
		}
		if key := "learn." + step + "_model"; q.unset(key) {
			def := q.renamedValue(key, models[step])
			m, err := q.text("Model for "+step+"?", "The "+runner+" runner's name for it; Enter keeps "+def+".", def,
				func(s string) error {
					if s == "" {
						return errors.New("name a model")
					}
					return nil
				})
			if err != nil {
				return err
			}
			if m != models[step] {
				a.Models[step] = m
			}
		}
		if key := "learn." + step + "_effort"; q.unset(key) {
			e, err := q.askEffort(step, runner, levels, q.renamedValue(key, efforts[step]))
			if err != nil {
				return err
			}
			if e != efforts[step] {
				a.Efforts[step] = e
			}
		}
	}
	return nil
}

// askEffort asks one step's effort from the runner's levels.
func (q *advancedQuestions) askEffort(name, runner string, levels []string, cur string) (string, error) {
	enter := "Enter passes no --effort."
	if cur != "" {
		enter = "Enter keeps " + cur + "."
	}
	return q.text("Effort for "+name+"?", "The "+runner+" runner's levels: "+strings.Join(levels, ", ")+"; "+enter, cur,
		func(s string) error {
			if s != "" && !slices.Contains(levels, s) {
				return fmt.Errorf("the %s runner takes %s", runner, strings.Join(levels, ", "))
			}
			return nil
		})
}

// askCheck asks for the command each staged diff runs through.
func (q *advancedQuestions) askCheck(after *config.Settings) error {
	if !q.ch.proposes || !q.unset("learn.check") {
		return nil
	}
	cur := after.Learn.Check
	chk, err := q.text("Command to run on each staged diff before commit?",
		"A nonzero exit holds that repo's proposal back, like gitleaks stdin --redact --no-banner; Enter for "+orNone(cur)+".", cur, nil)
	if err != nil {
		return err
	}
	if chk != cur {
		q.ch.answers.Check = chk
	}
	return nil
}

// askSchedule asks for the timer's schedule, checked as this machine's
// scheduler installs it.
func (q *advancedQuestions) askSchedule(*config.Settings) error {
	if !q.ch.answers.Schedule {
		return nil
	}
	cur := config.TimerSchedule(q.c)
	sched, err := q.text("When should the timer run `recall sync`?",
		"Five cron fields; sync runs each step only when it is due, so a daily timer still proposes at most weekly. Enter keeps "+cur+", "+config.ScheduleWords(cur)+".", cur,
		func(s string) error { return recur.CheckSchedule(initScheduler, s) })
	if err != nil {
		return err
	}
	if sched != cur {
		q.ch.answers.Cron = sched
	}
	return nil
}

// ghLoginTimeout bounds the gh call the assignee default comes from.
const ghLoginTimeout = 10 * time.Second

// ghLogin is the login gh is signed in as.
func ghLogin(ctx context.Context) (string, error) {
	if _, err := exec.LookPath(initGH); err != nil {
		return "", fmt.Errorf("%s isn't installed", initGH)
	}
	ctx, cancel := context.WithTimeout(ctx, ghLoginTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, initGH, "api", "user", "--jq", ".login").Output()
	login := strings.TrimSpace(string(out))
	if err != nil || login == "" || strings.ContainsAny(login, " \t\n@") {
		return "", errors.New("gh api user didn't print your login")
	}
	return login, nil
}

// plannedEnv is env with plan's settings, for counting what observing
// costs once init's answers are written.
func plannedEnv(c *config.Config, env *archiveEnv, plan []config.KV) (*archiveEnv, error) {
	s, err := c.With(plan).Settings(env.home, env.settings.Host)
	if err != nil {
		return nil, err
	}
	hs, err := adapters.Enabled(s)
	if err != nil {
		return nil, err
	}
	for i, h := range hs {
		for _, old := range env.harnesses {
			if old.Name() == h.Name() {
				hs[i] = old
			}
		}
	}
	e := *env
	e.settings, e.harnesses = s, hs
	return &e, nil
}

// splitLogins splits a comma-separated answer; nil for none.
func splitLogins(s string) []string {
	var out []string
	for _, l := range strings.Split(s, ",") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// notePrices marks each model the plan sets that prices.json has no price
// for through runner.
func notePrices(plan []config.KV, runner string) {
	for i, kv := range plan {
		if !strings.HasPrefix(kv.Key, "learn.") || !strings.HasSuffix(kv.Key, "_model") {
			continue
		}
		model := strings.Trim(kv.Value, `"`)
		if _, ok := config.Prices().Lookup(runner, model); !ok {
			plan[i].Why += "; no price for model " + model + " in prices.json"
		}
	}
}
