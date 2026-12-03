package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/recur"
)

// keepConfirmedRecur is plan with the recur.* rows of confirmed, the plan
// the summary showed, so a claim found after it doesn't change the timer.
func keepConfirmedRecur(confirmed, plan []config.KV) []config.KV {
	var out []config.KV
	for _, kv := range plan {
		if !strings.HasPrefix(kv.Key, "recur.") {
			out = append(out, kv)
		}
	}
	for _, kv := range confirmed {
		if strings.HasPrefix(kv.Key, "recur.") {
			out = append(out, kv)
		}
	}
	return out
}

// askTimer asks whether to run `recall sync` on the timer.
func (q *initQuestions) askTimer() error {
	c := q.c
	shared := config.SharedStore(q.env.settings.Store.Kind)
	if q.ch.answers.Store != "" {
		shared = config.SharedStore(q.ch.answers.Store)
	}
	if !q.unset("recur.jobs."+config.SyncJob+".command") || !(q.f.reconfigure || !q.env.settings.Recur.RunsLoop(q.ch.proposes, shared)) {
		return nil
	}
	what := "archives and observes"
	if q.ch.proposes {
		what = "archives, observes, and proposes"
	}
	def := 0
	if !config.DefaultAnswers().Schedule {
		def = 1
	}
	if on, ok := c.Get("recur.jobs." + config.SyncJob + ".enabled"); ok && on == false {
		def = 1
	}
	no := "no: I'll run `recall sync` myself"
	keep := false
	if old := stepJobs(q.env.settings); len(old) > 0 {
		what += ", and turns off " + strings.Join(old, ", ") + ", which it replaces"
		switch {
		case q.f.reconfigure && q.env.settings.Recur.OwnJobsRunLoop(q.ch.proposes, shared):
			no = "no: keep " + strings.Join(old, ", ") + ", which already " + plural(len(old), "runs", "run") + " every step"
		case q.f.reconfigure && def == 1:
			// Enter keeps what runs now.
			no = "no: keep " + strings.Join(old, ", ") + ", and I'll run `recall sync` myself"
			keep = true
		case q.f.reconfigure:
			no += ", and turn off " + strings.Join(old, ", ")
		}
	}
	i, err := q.choose("Run automatically?", "",
		[]prompt.Option{{Label: "yes: " + config.ScheduleWords(config.TimerSchedule(c)) + ", `recall sync` " + what}, {Label: no}}, def)
	if err != nil {
		return err
	}
	q.ch.answers.Schedule = i == 0
	q.ch.answers.KeepJobs = i == 1 && keep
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
		for _, step := range config.LoopSteps {
			if config.RunsStep(j.Command, step) {
				out = append(out, name)
				break
			}
		}
	}
	return out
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
func installTimer(env *archiveEnv) error {
	warn := func(err error) {
		say("warning: couldn't install the timer: %v\n", err)
	}
	self, err := os.Executable()
	if err != nil {
		warn(err)
		return err
	}
	setup, err := recur.LoadSetup(env.settings, self, os.Getenv(config.EnvVar), env.home)
	if err != nil {
		warn(err)
		return err
	}
	sched, err := recur.New(initScheduler, setup)
	if err != nil {
		warn(err)
		return err
	}
	if _, err := sched.Sync(env.settings.Recur.Jobs, false, prefixWriter{"timer: "}); err != nil {
		warn(err)
		return err
	}
	if j, ok := env.settings.Recur.Jobs[config.SyncJob]; ok {
		say("timer: %s runs `%s` on %q (%s)\n", config.SyncJob, j.Command, j.Schedule, initScheduler)
	} else {
		fmt.Printf("timer: %s is off\n", config.SyncJob)
	}
	return nil
}
