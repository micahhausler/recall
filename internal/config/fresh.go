package config

import (
	"fmt"
	"strconv"
	"strings"
)

// KV is one config key and the raw TOML value to set it to.
type KV struct {
	Key, Value string
	// Why says what the value buys, for the person reading the plan.
	Why string
}

// The commands behind the loop's three steps. A hook step is covered when
// an enabled recur job's command runs the same step, judged by the step's
// command and never by whether any job exists: the hook worker skips a
// covered step, and recall init leaves its key off, so a step never runs
// twice.
const (
	StepArchive = "recall archive"
	StepMap     = "recall observe"
	StepLearn   = "recall propose"
)

// Covers reports whether an enabled recur job's command already runs step.
func (r RecurSettings) Covers(step string) bool {
	for _, j := range r.Jobs {
		if RunsStep(j.Command, step) {
			return true
		}
	}
	return false
}

// RunsStep reports whether command runs step under its new or old spelling,
// matched on whole words in each shell command it chains; `recall sync`
// runs every step.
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
		w1, w2 := word(i+1), word(i+2)
		if w1 == "sync" {
			return true // runs every step
		}
		switch step {
		case StepArchive:
			if (w1 == "archive-chats" && (w2 == "run" || w2 == "")) || (w1 == "archive" && w2 == "") {
				return true
			}
		case StepMap:
			if (w1 == "learn" && w2 == "map") || w1 == "observe" {
				return true
			}
		case StepLearn:
			if (w1 == "learn" && w2 == "run") || w1 == "propose" {
				return true
			}
		}
	}
	return false
}

// Fresh returns what `recall init` sets on a machine, so it goes from
// install to a first reviewed proposal with no bucket, no scheduler, no git
// remote, and no hand-edited TOML: the session hooks are the default way to
// run the loop, and recur jobs stay the opt-in for a fixed schedule. It
// never changes a key a config file already sets, and it leaves a hook step
// off when an enabled recur job's command already runs that step, judged
// step by step, so a machine that schedules part of the loop keeps it and
// gets hooks for the rest. The store needs no key: it is a local directory
// by default.
//
// existing says whether any config file was already there. The review moves
// to a local branch only on a machine with no config at all: a machine with
// one relies on learn.review's default, pull requests, and switching it
// would silently reroute its proposals. host is this machine's name, so a
// note about another machine's claim shows both sides. reducer, when set,
// is asked for the host that already runs the reduce on this machine's
// store, so only one machine per store proposes; nil means none is known.
// What init leaves alone it says in notes, with the command that changes it.
//
// With no enabled harness whose session-end hook can run the loop (Kiro's
// kills every process it starts, the detached worker included), each step
// becomes a recur job instead, and path, the PATH init runs with, becomes
// recur.env's PATH so the scheduler finds recall and the harness CLI.
func Fresh(c *Config, existing bool, host string, reducer func() (string, error), path string) (plan []KV, notes []string) {
	unset := func(key string) bool { _, ok := c.Get(key); return !ok }
	if unset("learn.review") {
		if existing {
			notes = append(notes, "learn.review = \"pr\" (the default, unchanged): proposals go up as pull requests; "+
				"`recall config set learn.review '\"branch\"'` keeps them on a local branch instead")
		} else {
			plan = append(plan, KV{"learn.review", `"branch"`, "review proposals on a local branch in each checkout; no git remote or gh needed"})
		}
	}
	commands := jobCommands(c)
	covered := func(step string) bool {
		for _, cmd := range commands {
			if RunsStep(cmd, step) {
				return true
			}
		}
		return false
	}
	if !c.hookRunsLoop() {
		return freshJobs(c, unset, covered, host, reducer, path, plan, notes)
	}
	if unset("hooks.map") {
		if covered(StepMap) {
			notes = append(notes, "hooks.map stays off: a recur job already runs `"+StepMap+"`")
		} else {
			plan = append(plan, KV{"hooks.map", "true", "observe each session from now on when it goes quiet, from the plugin's session-end hook"})
		}
	}
	if unset("hooks.archive") {
		if covered(StepArchive) {
			notes = append(notes, "hooks.archive stays off: a recur job already runs `"+StepArchive+"`")
		} else {
			plan = append(plan, KV{"hooks.archive", "true", "keep a weekly archive of transcripts in the store, from the same hook"})
		}
	}
	if unset("hooks.learn_every") {
		claim, err := "", error(nil)
		if !covered(StepLearn) && reducer != nil {
			claim, err = reducer()
		}
		switch {
		case covered(StepLearn):
			notes = append(notes, "hooks.learn_every stays off: a recur job already runs `"+StepLearn+"`")
		case err != nil:
			notes = append(notes, fmt.Sprintf("hooks.learn_every stays off: couldn't check the store for its proposing machine (%v); "+
				"turn it on on one machine with `recall config set hooks.learn_every 7`", err))
		case claim != "":
			notes = append(notes, fmt.Sprintf("hooks.learn_every stays off: %s is this store's proposing machine (this machine is %s), "+
				"and one proposing machine per store avoids duplicate proposals; if %s is gone, `recall learn reducer --take` moves the claim here", claim, host, claim))
		default:
			plan = append(plan, KV{"hooks.learn_every", "7", "propose changes once a week, from the same hook: one propose and one apply model call"})
		}
	}
	return plan, notes
}

// hookRunsLoop is HookRunsLoop for a config not yet resolved into settings:
// Claude Code is on unless harness.claude.enabled is false, and any other
// harness is on once it has a [harness.<name>] table that doesn't turn it off.
func (c *Config) hookRunsLoop() bool {
	for _, h := range harnesses {
		if !h.hookRunsLoop {
			continue
		}
		if on, ok := c.Get("harness." + h.name + ".enabled"); ok && on == false {
			continue
		}
		if _, declared := c.Get("harness." + h.name); declared || h.name == HarnessClaude {
			return true
		}
	}
	return false
}

// The recur jobs init declares on a machine with no usable session-end hook, one
// per loop step, under names a job the owner wrote is unlikely to use.
var freshJobSteps = []struct{ name, schedule, step, command, why string }{
	{"recall-archive", "0 12 * * 1", StepArchive, StepArchive, "keep a weekly archive of transcripts in the store, every Monday"},
	{"recall-map", "0 */6 * * *", StepMap, StepMap + " --idle 6h", "observe sessions that have been quiet for six hours, every six hours"},
	{"recall-learn", "0 13 * * 1", StepLearn, StepLearn, "propose changes once a week, every Monday after the archive: one propose and one apply model call"},
}

// freshJobs is Fresh for a machine with no usable session-end hook: the same three
// steps and the same one-reducer-per-store rule, as recur jobs.
func freshJobs(c *Config, unset func(string) bool, covered func(string) bool, host string,
	reducer func() (string, error), path string, plan []KV, notes []string) ([]KV, []string) {
	added := false
	for _, j := range freshJobSteps {
		base, step := "recur.jobs."+j.name, j.step
		switch {
		case covered(step):
			notes = append(notes, fmt.Sprintf("no %s job: a recur job already runs `%s`", j.name, step))
			continue
		case !unset(base + ".command"):
			notes = append(notes, fmt.Sprintf("%s.command is already set; left as it is", base))
			continue
		}
		if step == StepLearn && reducer != nil {
			claim, err := reducer()
			if err != nil {
				notes = append(notes, fmt.Sprintf("no %s job: couldn't check the store for its proposing machine (%v)", j.name, err))
				continue
			}
			if claim != "" {
				notes = append(notes, fmt.Sprintf("no %s job: %s is this store's proposing machine (this machine is %s), "+
					"and one proposing machine per store avoids duplicate proposals; if %s is gone, `recall learn reducer --take` moves the claim here", j.name, claim, host, claim))
				continue
			}
		}
		plan = append(plan,
			KV{base + ".schedule", strconv.Quote(j.schedule), j.why},
			KV{base + ".command", strconv.Quote(j.command), "the step that job runs; `recall recur sync` installs it"})
		added = true
	}
	if added && unset("recur.env") && path != "" {
		plan = append(plan, KV{"recur.env", "[" + strconv.Quote("PATH="+path) + "]",
			"the PATH init ran with, so the scheduler finds recall and the harness CLI"})
	}
	return plan, notes
}

// jobCommands lists the commands of the enabled recur jobs.
func jobCommands(c *Config) []string {
	var out []string
	for _, name := range c.tableNames("recur.jobs") {
		base := "recur.jobs." + name
		if v, ok := c.Get(base + ".enabled"); ok {
			if enabled, ok := v.(bool); ok && !enabled {
				continue
			}
		}
		if v, ok := c.Get(base + ".command"); ok {
			if cmd, ok := v.(string); ok {
				out = append(out, cmd)
			}
		}
	}
	return out
}

// With is c with plan's values set, in memory only.
func (c *Config) With(plan []KV) *Config {
	values := copyTree(c.values)
	for _, kv := range plan {
		setLeaf(values, strings.Split(kv.Key, "."), parseValue(kv.Value))
	}
	return &Config{Base: c.Base, values: values, origin: c.origin, tables: c.tables}
}
