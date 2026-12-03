package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// KV is one config key and the raw TOML value to set it to.
type KV struct {
	Key, Value string
	// Why says what the value buys, for the person reading the plan.
	Why string
}

// LoopSteps are the loop's steps a recur job's command can run, by their
// user-facing names.
var LoopSteps = []string{"archive", "observe", "propose"}

// UploadStep copies a machine's observations from pending/ to a store
// that isn't fs; only `recall sync` runs it.
const UploadStep = "upload"

// SharedStore reports whether a store kind holds observations in pending/
// until an upload, as every kind but fs does.
func SharedStore(kind string) bool {
	return kind != "" && kind != "fs"
}

// LoopStepsOn are the steps a machine runs on a store: LoopSteps, plus
// UploadStep when shared.
func LoopStepsOn(shared bool) []string {
	if shared {
		return append(slices.Clone(LoopSteps), UploadStep)
	}
	return LoopSteps
}

// JobRuns reports whether an enabled recur job's command runs step, one of
// LoopStepsOn's.
func (r RecurSettings) JobRuns(step string) bool {
	for _, j := range r.Jobs {
		if RunsStep(j.Command, step) {
			return true
		}
	}
	return false
}

// RunsLoop reports whether enabled recur jobs run every step a machine
// needs: archive and observe, plus propose when it proposes, plus upload
// on a shared store.
func (r RecurSettings) RunsLoop(proposes, shared bool) bool {
	return runsLoop(r.JobRuns, proposes, shared)
}

// OwnJobsRunLoop is RunsLoop without the timer.
func (r RecurSettings) OwnJobsRunLoop(proposes, shared bool) bool {
	return runsLoop(func(step string) bool {
		for name, j := range r.Jobs {
			if name != SyncJob && RunsStep(j.Command, step) {
				return true
			}
		}
		return false
	}, proposes, shared)
}

func runsLoop(runs func(step string) bool, proposes, shared bool) bool {
	for _, step := range LoopStepsOn(shared) {
		if (step != "propose" || proposes) && !runs(step) {
			return false
		}
	}
	return true
}

// RunsStep reports whether command runs step under its new or old spelling,
// matched on whole words in each shell command it chains; `recall sync`
// runs every step, and is the only command that runs UploadStep.
func RunsStep(command, step string) bool {
	for _, line := range strings.Split(command, "\n") {
		for _, part := range strings.FieldsFunc(stripComment(line), func(r rune) bool { return strings.ContainsRune(";&|()", r) }) {
			if wordsRunStep(commandWords(part), step) {
				return true
			}
		}
	}
	return false
}

// stripComment drops a shell comment: a # that starts a word.
func stripComment(line string) string {
	for i, r := range line {
		if r == '#' && (i == 0 || strings.ContainsRune(" \t;&|()", rune(line[i-1]))) {
			return line[:i]
		}
	}
	return line
}

// commandWords are a command's words up to its first redirect.
func commandWords(part string) []string {
	var words []string
	for _, w := range strings.FieldsFunc(part, func(r rune) bool { return strings.ContainsRune(" \t\"'", r) }) {
		if i := strings.IndexAny(w, "<>"); i >= 0 {
			if w = w[:i]; strings.Trim(w, "0123456789") != "" {
				words = append(words, w)
			}
			break
		}
		words = append(words, w)
	}
	return words
}

func wordsRunStep(words []string, step string) bool {
	word := func(i int) string {
		if i >= len(words) || strings.HasPrefix(words[i], "-") {
			return ""
		}
		return words[i]
	}
	for i, w := range words {
		if w != "recall" && !strings.HasSuffix(w, "/recall") {
			continue
		}
		if changesNothing(words[i+1:]) {
			continue
		}
		w1, w2 := word(i+1), word(i+2)
		if w1 == "sync" {
			return true // runs every step
		}
		switch step {
		case "archive":
			if (w1 == "archive-chats" && (w2 == "run" || w2 == "")) || (w1 == "archive" && w2 == "") {
				return true
			}
		case "observe":
			if (w1 == "learn" && w2 == "map") || w1 == "observe" {
				return true
			}
		case "propose":
			if (w1 == "learn" && w2 == "run") || w1 == "propose" {
				return true
			}
		}
	}
	return false
}

// changesNothing: a recall invocation's flags make it a dry run or help.
func changesNothing(args []string) bool {
	for _, a := range args {
		if a == "recall" || strings.HasSuffix(a, "/recall") {
			return false
		}
		switch strings.TrimLeft(a, "-") {
		case "dry-run", "dry-run=true", "help", "h":
			if strings.HasPrefix(a, "-") {
				return true
			}
		}
	}
	return false
}

// SyncJob is the recur job init declares for the timer.
// SyncDefaultSchedule is the schedule init writes for it; the owner may change it.
const (
	SyncJob             = "recall-sync"
	SyncDefaultSchedule = "0 12 * * 1"
	SyncCommand         = "recall sync"
)

// TimerSchedule is the schedule c gives the SyncJob, or
// SyncDefaultSchedule when c gives none.
func TimerSchedule(c *Config) string {
	if v, ok := c.Get("recur.jobs." + SyncJob + ".schedule"); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	return SyncDefaultSchedule
}

// ScheduleWords describes a timer schedule in init's questions and plan.
func ScheduleWords(sched string) string {
	if sched == SyncDefaultSchedule {
		return "every Monday at noon"
	}
	return "on the cron schedule `" + sched + "`"
}

// Answers are init's answers: the questions' and what init detected.
type Answers struct {
	// Store is the store kind question 1 chose; "" keeps the configured one.
	Store string
	// Proposes: this machine writes proposals, so Review and Repos apply.
	Proposes bool
	// Review is learn.review's answer.
	Review string
	// Repos is learn.repos's answer; nil leaves the key alone.
	Repos []string
	// Schedule: install the `recall sync` timer.
	Schedule bool
	// KeepJobs: a reconfigured no keeps the recur jobs that run loop steps.
	KeepJobs bool
	// Cron is the timer's five-field schedule; "" keeps the configured
	// one, or SyncDefaultSchedule when none is.
	Cron string
	// Detected are known harnesses with sessions on disk.
	Detected []string
	// Runner is learn.runner's answer; "" leaves the key alone.
	Runner string
	// Home is the home directory Detected was read under.
	Home string
	// NoCLI are known harnesses whose CLI isn't on PATH; init pins none.
	NoCLI []string
	// Reconfigure re-answers keys a file already sets.
	Reconfigure bool
	// S3 is the bucket and run profile when Store is "s3".
	S3 *S3Answer

	// The --advanced answers; a zero value leaves its key alone.
	// Off are detected harnesses to turn off, and On those to keep on,
	// which with Reconfigure turns on one a file turned off.
	Off, On []string
	// Credentials is review.credentials.command, and Assignees
	// review.assignees; both apply only with Proposes.
	Credentials, Assignees []string
	// RedactOff turns archive-chats.redact off.
	RedactOff bool
	// Models and Efforts are learn.<step>_model and learn.<step>_effort by
	// step: observe, propose, apply.
	Models, Efforts map[string]string
	// Check is learn.check.
	Check string
}

// S3Answer is the shared store init set up or joined; the setup profile
// is never among them.
type S3Answer struct {
	Profile, Region, Bucket string
}

// Steps are the loop's model steps, in the order init asks about them.
var Steps = []string{"observe", "propose", "apply"}

// DefaultAnswers are what Enter gives on a new machine with no repos picked.
func DefaultAnswers() Answers {
	return Answers{Store: "fs", Proposes: true, Review: "branch", Repos: []string{}, Schedule: true}
}

// Fresh returns what `recall init` sets for a: the store, review, repos,
// and the recall sync timer, plus any detected harness not yet on and
// the runner (see runner). It never changes a key a config file already
// sets unless a.Reconfigure, and it says in notes what it kept. path, the
// PATH init runs with, becomes recur.env's PATH so the scheduler finds
// recall and the harness CLI.
func Fresh(c *Config, a Answers, path string) (plan []KV, notes []string) {
	f := &fresh{c: c, a: a}
	f.harnesses()
	f.runner()
	f.store()
	if a.Proposes {
		f.review()
	}
	f.timer(path)
	f.add(advanced(a, f.ask)...)
	return f.plan, f.notes
}

// fresh is one Fresh: the config, the answers, and the plan and notes so far.
type fresh struct {
	c     *Config
	a     Answers
	plan  []KV
	notes []string
}

func (f *fresh) set(key string) bool { _, ok := f.c.Get(key); return ok }

// ask: init may write key; a key a file sets is noted as kept instead.
func (f *fresh) ask(key string) bool {
	if !f.set(key) || f.a.Reconfigure {
		return true
	}
	v, _ := f.c.Get(key)
	f.notes = append(f.notes, fmt.Sprintf("%s = %s, as configured", key, tomlValue(v)))
	return false
}

func (f *fresh) add(kv ...KV) { f.plan = append(f.plan, kv...) }

func (f *fresh) note(format string, args ...any) {
	f.notes = append(f.notes, fmt.Sprintf(format, args...))
}

// harnesses turns detected harnesses on, and off where the answers say.
func (f *fresh) harnesses() {
	c, a := f.c, f.a
	for _, name := range a.Detected {
		if slices.Contains(a.Off, name) {
			if f.ask("harness." + name + ".enabled") {
				f.add(KV{"harness." + name + ".enabled", "false", "stop archiving and observing " + name + " sessions"})
			}
			continue
		}
		if c.harnessOn(name, a.Home) {
			continue
		}
		if f.set("harness."+name+".enabled") && !(a.Reconfigure && slices.Contains(a.On, name)) {
			f.note("harness.%s.enabled = false, as configured, though its sessions are on disk", name)
			continue
		}
		f.add(KV{"harness." + name + ".enabled", "true", "archive and observe " + name + " sessions, found on disk"})
	}
}

// runner plans learn.runner's answer. With none, it pins the planned
// primary harness when no file sets the key and that harness isn't the
// default one, so the default harness being enabled later doesn't move
// the loop to another vendor's CLI.
func (f *fresh) runner() {
	if f.a.Runner == "" {
		f.pin()
		return
	}
	v, set := f.c.Get("learn.runner")
	cur, _ := v.(string)
	why := "as init sets it"
	if set && cur != f.a.Runner {
		why += ", in place of " + tomlValue(v) + " set before"
	}
	// Why is the runner line's how-phrase, not a bullet.
	f.add(KV{"learn.runner", strconv.Quote(f.a.Runner), why})
}

// pin is runner's no-answer branch.
func (f *fresh) pin() {
	if f.set("learn.runner") {
		return
	}
	s, err := f.c.With(f.plan).Settings(f.a.Home, "")
	if err != nil {
		return
	}
	p := PrimaryHarness(s.Harnesses)
	if p == defaultHarness() || slices.Contains(f.a.NoCLI, p) {
		return
	}
	f.add(KV{"learn.runner", strconv.Quote(p), "as init sets it, so it stays if " + defaultHarness() + " is enabled later"})
}

// store plans the bucket init set up or joined, or the fs store unless a
// file sets the kind the answers want.
func (f *fresh) store() {
	c, a := f.c, f.a
	kind, _ := c.Get("store.kind")
	if a.Store == "s3" && a.S3 != nil {
		f.s3(kind)
	} else if !f.set("store.kind") || (a.Store != "" && kind != a.Store) {
		if f.set("store.path") {
			f.add(KV{"store.kind", `"fs"`, "keep archives and observations in store.path, a local directory"})
		} else {
			f.add(KV{"store.kind", `"fs"`, "keep archives and observations in ~/" + DefaultStoreDir + ", a local directory"},
				KV{"store.path", strconv.Quote("~/" + DefaultStoreDir), "the store's directory"})
		}
	}
	if f.set("store.kind") && (a.Store == "" || kind == a.Store) && !(a.Store == "s3" && a.Reconfigure) {
		f.note("store.kind = %s, as configured", tomlValue(kind))
	}
}

// s3 plans the bucket init set up or joined; kind is store.kind before.
func (f *fresh) s3(kind any) {
	c, a := f.c, f.a
	if kind != "s3" || a.Reconfigure {
		f.add(KV{"store.kind", `"s3"`, "keep archives and observations in the bucket every machine shares"})
	}
	// The values init set up or joined with win over a file's, so
	// the store config names is the one init checked.
	profileWhy := "reach the bucket with the AWS profile " + a.S3.Profile
	if a.S3.Profile == "" {
		profileWhy = "reach the bucket with the default credential chain"
	}
	for _, kv := range []KV{
		{"store.s3.profile", a.S3.Profile, profileWhy},
		{"store.s3.region", a.S3.Region, "the bucket is in " + a.S3.Region},
		{"store.s3.bucket", a.S3.Bucket, "the bucket s3://" + a.S3.Bucket},
	} {
		if v, ok := c.Get(kv.Key); (ok && v != kv.Value) || (!ok && kv.Value != "") {
			if ok {
				kv.Why += ", in place of " + tomlValue(v) + " set before"
			}
			f.add(KV{kv.Key, strconv.Quote(kv.Value), kv.Why})
		}
	}
}

// review plans how proposals are reviewed and which repos get them.
func (f *fresh) review() {
	a := f.a
	if f.ask("learn.review") && a.Review != "" {
		why := "review proposals on a local branch in each checkout; no git remote or gh needed"
		if a.Review == "pr" {
			why = "review proposals as pull requests on each repo's remote"
		}
		f.add(KV{"learn.review", strconv.Quote(a.Review), why})
	}
	if f.ask("learn.repos") && a.Repos != nil {
		quoted := make([]string, len(a.Repos))
		for i, r := range a.Repos {
			quoted[i] = strconv.Quote(r)
		}
		why := "propose changes to your context files only, in no repo's own files"
		if len(a.Repos) > 0 {
			why = "let proposals change the context files of " + strings.Join(a.Repos, ", ")
		}
		f.add(KV{"learn.repos", "[" + strings.Join(quoted, ", ") + "]", why})
	}
}

// timer plans the SyncJob, or turns it off on a reconfigured no.
func (f *fresh) timer(path string) {
	c, a := f.c, f.a
	base := "recur.jobs." + SyncJob
	switch {
	case !a.Reconfigure && f.set(base+".command"):
		if on, ok := c.Get(base + ".enabled"); ok && on == false {
			f.note("%s.command is already set, and the timer is off (%s.enabled = false); `recall init --reconfigure` turns it on", base, base)
		} else {
			f.note("%s.command is already set; left as it is", base)
			f.recurEnv(path)
			if cmd, ok := c.Get(base + ".command"); ok {
				f.replaceStepJobs(fmt.Sprint(cmd))
			}
		}
	case !a.Reconfigure && jobsRunLoop(c, a):
		f.note("no %s job: recur jobs already run every step this machine needs", SyncJob)
	case a.Schedule:
		f.timerOn(path)
	case a.Reconfigure:
		if f.set(base + ".command") {
			f.add(KV{base + ".enabled", "false", "turn the timer off"})
		}
		if jobsRunLoop(c, a) {
			f.note("the recur jobs that already run every step this machine needs stay on")
			return
		}
		if a.KeepJobs {
			f.note("the recur jobs that run loop steps stay on: %s", strings.Join(ownJobs(c), ", "))
			return
		}
		for _, name := range jobsCovering(c) {
			if name != SyncJob {
				f.add(KV{"recur.jobs." + name + ".enabled", "false", "turn off the recur job " + name})
			}
		}
	}
}

// timerOn plans the SyncJob's schedule, command, and PATH, and turns off
// the recur jobs it replaces.
func (f *fresh) timerOn(path string) {
	c, a := f.c, f.a
	base := "recur.jobs." + SyncJob
	what := "archive and observe"
	if a.Proposes {
		what = "archive, observe, and propose"
	}
	sched := a.Cron
	if sched == "" {
		sched = TimerSchedule(c)
	}
	// A schedule a file already sets stays there, so later edits to it apply.
	if v, ok := c.Get(base + ".schedule"); !ok || v != sched {
		f.add(KV{base + ".schedule", strconv.Quote(sched), "run `" + SyncCommand + "` " + ScheduleWords(sched) + ": " + what})
	} else {
		f.note("the timer's schedule, `%s`, as %s.schedule sets it; `%s` will %s", sched, base, SyncCommand, what)
	}
	f.add(KV{base + ".command", strconv.Quote(SyncCommand), "the command the timer runs"})
	if on, ok := c.Get(base + ".enabled"); ok && on == false {
		f.add(KV{base + ".enabled", "true", "turn the timer back on"})
	}
	f.replaceStepJobs(SyncCommand)
	if a.Reconfigure {
		f.setRecurEnv(path)
	} else {
		f.recurEnv(path)
	}
}

// replaceStepJobs turns off the recur jobs the timer's command replaces:
// those whose every loop step it runs.
func (f *fresh) replaceStepJobs(command string) {
	for _, name := range ownJobs(f.c) {
		job, _ := f.c.Get("recur.jobs." + name + ".command")
		replaced := true
		for _, step := range LoopSteps {
			if RunsStep(fmt.Sprint(job), step) && !RunsStep(command, step) {
				replaced = false
			}
		}
		if replaced {
			f.add(KV{"recur.jobs." + name + ".enabled", "false",
				"turn off the recur job " + name + ", since `" + command + "` runs its step"})
		}
	}
}

// recurEnv plans recur.env's PATH when no file sets recur.env.
func (f *fresh) recurEnv(path string) {
	if !f.set("recur.env") {
		f.setRecurEnv(path)
	}
}

// setRecurEnv plans recur.env with PATH set to path, the PATH init ran with.
func (f *fresh) setRecurEnv(path string) {
	if cleanRecurPath(path) != "" {
		f.add(KV{"recur.env", recurEnvWithPath(f.c, path),
			"the PATH init ran with, so the scheduler finds recall and the harness CLI"})
	}
}

// advanced is the plan for --advanced's answers.
func advanced(a Answers, ask func(string) bool) []KV {
	var plan []KV
	list := func(v []string) string {
		quoted := make([]string, len(v))
		for i, s := range v {
			quoted[i] = strconv.Quote(s)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	if a.Proposes && len(a.Credentials) > 0 && ask("review.credentials.command") {
		plan = append(plan, KV{"review.credentials.command", list(a.Credentials), "open pull requests as the bot " + a.Credentials[0] + " supplies a credential for"})
	}
	if a.Proposes && len(a.Assignees) > 0 && ask("review.assignees") {
		plan = append(plan, KV{"review.assignees", list(a.Assignees), "assign each pull request to " + strings.Join(a.Assignees, ", ")})
	}
	if a.RedactOff && ask("archive-chats.redact") {
		plan = append(plan, KV{"archive-chats.redact", "false", "turn redaction off"})
	}
	for _, kind := range []string{"model", "effort"} {
		values := a.Models
		if kind == "effort" {
			values = a.Efforts
		}
		for _, step := range Steps {
			key := "learn." + step + "_" + kind
			if v := values[step]; v != "" && ask(key) {
				plan = append(plan, KV{key, strconv.Quote(v), step + " with " + kind + " " + v})
			}
		}
	}
	if a.Proposes && a.Check != "" && ask("learn.check") {
		plan = append(plan, KV{"learn.check", strconv.Quote(a.Check), "run `" + a.Check + "` on each staged diff; nonzero holds that repo back"})
	}
	return plan
}

// ownJobs is jobsCovering without the timer.
func ownJobs(c *Config) []string {
	var out []string
	for _, name := range jobsCovering(c) {
		if name != SyncJob {
			out = append(out, name)
		}
	}
	return out
}

// jobsCovering names the enabled recur jobs whose command runs a loop step.
func jobsCovering(c *Config) []string {
	var out []string
	for _, name := range c.tableNames("recur.jobs") {
		base := "recur.jobs." + name
		if v, ok := c.Get(base + ".enabled"); ok && v == false {
			continue
		}
		cmd, _ := c.Get(base + ".command")
		s, _ := cmd.(string)
		for _, step := range LoopSteps {
			if RunsStep(s, step) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// recurEnvWithPath is recur.env with its PATH entry set to path, keeping
// every other entry in order.
func recurEnvWithPath(c *Config, path string) string {
	entry := strconv.Quote("PATH=" + cleanRecurPath(path))
	var out []string
	replaced := false
	if v, ok := c.Get("recur.env"); ok {
		list, _ := v.([]any)
		for _, e := range list {
			s, _ := e.(string)
			if strings.HasPrefix(s, "PATH=") {
				if !replaced {
					out = append(out, entry)
					replaced = true
				}
				continue
			}
			out = append(out, strconv.Quote(s))
		}
	}
	if !replaced {
		out = append(out, entry)
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// cleanRecurPath is path without empty, relative, or temporary entries,
// in order.
func cleanRecurPath(path string) string {
	tmp := filepath.Clean(os.TempDir())
	var keep []string
	for _, e := range filepath.SplitList(path) {
		if e == "" || !filepath.IsAbs(e) {
			continue
		}
		if c := filepath.Clean(e); c == tmp || strings.HasPrefix(c, tmp+string(filepath.Separator)) {
			continue
		}
		keep = append(keep, e)
	}
	return strings.Join(keep, string(os.PathListSeparator))
}

// jobsRunLoop reports whether c's enabled recur jobs, other than the
// timer, run every step a machine needs on the store a chooses.
func jobsRunLoop(c *Config, a Answers) bool {
	kind := a.Store
	if kind == "" {
		v, _ := c.Get("store.kind")
		kind, _ = v.(string)
	}
	var cmds []string
	for _, name := range jobsCovering(c) {
		if name == SyncJob {
			continue
		}
		v, _ := c.Get("recur.jobs." + name + ".command")
		s, _ := v.(string)
		cmds = append(cmds, s)
	}
	return runsLoop(func(step string) bool {
		for _, cmd := range cmds {
			if RunsStep(cmd, step) {
				return true
			}
		}
		return false
	}, a.Proposes, SharedStore(kind))
}

// tomlValue renders a loaded value for a note.
func tomlValue(v any) string {
	switch x := v.(type) {
	case string:
		return strconv.Quote(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = tomlValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return fmt.Sprint(v)
}

// harnessOn is whether a harness is enabled before settings resolve: one
// with a [harness.<name>] table that doesn't disable it, or the default
// harness when defaultHarnessOn says so.
func (c *Config) harnessOn(name, home string) bool {
	if on, ok := c.Get("harness." + name + ".enabled"); ok && on == false {
		return false
	}
	_, declared := c.Get("harness." + name)
	if declared || name != defaultHarness() {
		return declared
	}
	others := false
	for _, other := range c.tableNames("harness") {
		others = others || (other != name && c.harnessOn(other, home))
	}
	return defaultHarnessOn(false, others, home)
}

// With is c with plan's values set, in memory only.
func (c *Config) With(plan []KV) *Config {
	values := copyTree(c.values)
	for _, kv := range plan {
		setLeaf(values, strings.Split(kv.Key, "."), parseValue(kv.Key, kv.Value))
	}
	return &Config{Base: c.Base, values: values, origin: c.origin, tables: c.tables}
}
