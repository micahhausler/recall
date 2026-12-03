package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Settings decodes the merged config into the typed view. home expands ~ in
// paths and hostname fills the host default.
func (c *Config) Settings(home, hostname string) (*Settings, error) {
	s := defaultSettings(home, hostname)
	d := &decoder{c: c, home: home}
	d.store(s)
	d.flag("archive-chats.redact", &s.Archive.Redact)
	d.str("recur.cron_tz", &s.Recur.CronTZ)
	d.list("lint.ignore", "an array of strings", "an array of strings", func(_ int, v string) bool {
		s.Lint.Ignore = append(s.Lint.Ignore, ExpandHome(v, home))
		return true
	})
	d.learn(s)
	d.review(s)
	d.keep(s)
	d.learnPaths(s)
	d.list("recur.env", "an array of strings", "an array of strings", func(_ int, v string) bool {
		s.Recur.Env = append(s.Recur.Env, v)
		return true
	})
	d.extensions(s)
	d.harnesses(s)
	c.harnessDefaults(s, home)
	d.efforts(s)
	d.jobs(s)
	if d.err != nil {
		return nil, d.err
	}
	return s, nil
}

// defaultSettings is the Settings no config file changes.
func defaultSettings(home, hostname string) *Settings {
	return &Settings{
		Host: hostname,
		Store: StoreSettings{
			Kind: "fs",
			Path: filepath.Join(home, "recall-store"),
		},
		Archive:   ArchiveSettings{Redact: true},
		Harnesses: map[string]HarnessSettings{},
		Keep:      KeepSettings{Bin: filepath.Join(home, "bin")},
		Recur:     RecurSettings{Jobs: map[string]Job{}, Off: map[string]Job{}},
		// The credential package's DefaultTimeout.
		Review: ReviewSettings{Credentials: CredentialSettings{Timeout: 30 * time.Second}},
		// The runner, models, targets, skills, and evidence trailer follow
		// the enabled harnesses, so harnessDefaults fills them in.
		Learn: LearnSettings{
			RetireDays:     90,
			ObserveWorkers: 4,
			Bin:            filepath.Join(home, "bin"),
			Review:         "pr",
		},
	}
}

// decoder reads typed keys; err is the first failure, after which it
// reads nothing more.
type decoder struct {
	c    *Config
	home string
	err  error
}

func (d *decoder) str(key string, dst *string) {
	if v, ok := d.c.Get(key); ok && d.err == nil {
		sv, ok := v.(string)
		if !ok {
			d.err = d.c.typeErr(key, "a string", v)
			return
		}
		*dst = sv
	}
}

func (d *decoder) num(key string, dst *int) {
	if v, ok := d.c.Get(key); ok && d.err == nil {
		iv, ok := v.(int64)
		if !ok {
			d.err = d.c.typeErr(key, "an integer", v)
			return
		}
		*dst = int(iv)
	}
}

func (d *decoder) path(key string, dst *string) {
	d.str(key, dst)
	*dst = ExpandHome(*dst, d.home)
}

func (d *decoder) flag(key string, dst *bool) { d.c.boolKey(key, dst, &d.err) }

// list reads key as an array of strings, want naming the array and
// eachWant an element in a type error, and passes each element to add,
// which returns false to stop.
func (d *decoder) list(key, want, eachWant string, add func(i int, v string) bool) {
	v, ok := d.c.Get(key)
	if !ok || d.err != nil {
		return
	}
	l, lok := v.([]any)
	if !lok {
		d.err = d.c.typeErr(key, want, v)
		return
	}
	for i, e := range l {
		ev, sok := e.(string)
		if !sok {
			d.err = d.c.typeErr(key, eachWant, e)
			return
		}
		if !add(i, ev) {
			return
		}
	}
}

// fail sets err to a message at key's origin.
func (d *decoder) fail(key, format string, args ...any) {
	o, _ := d.c.Origin(key)
	d.err = fmt.Errorf("%s: "+format, append([]any{o}, args...)...)
}

func (d *decoder) store(s *Settings) {
	d.str("host", &s.Host)
	d.str("store.kind", &s.Store.Kind)
	d.path("store.path", &s.Store.Path)
	d.str("store.s3.profile", &s.Store.S3.Profile)
	d.str("store.s3.region", &s.Store.S3.Region)
	d.str("store.s3.bucket", &s.Store.S3.Bucket)
	d.str("store.s3.endpoint", &s.Store.S3.Endpoint)
	if d.err == nil && s.Store.Kind == "s3" && s.Store.S3.Bucket == "" {
		d.fail("store.kind", "store.kind is \"s3\" and store.s3.bucket is unset; name the bucket with recall config set store.s3.bucket <name>")
	}
}

func (d *decoder) learn(s *Settings) {
	l := &s.Learn
	d.str("learn.runner", &l.Runner)
	d.str("learn.observe_model", &l.ObserveModel)
	d.str("learn.propose_model", &l.ProposeModel)
	d.str("learn.observe_effort", &l.ObserveEffort)
	d.str("learn.propose_effort", &l.ProposeEffort)
	d.str("learn.apply_effort", &l.ApplyEffort)
	d.path("learn.repo_notes", &l.RepoNotes)
	d.num("learn.retire_days", &l.RetireDays)
	d.num("learn.budget", &l.Budget)
	d.num("learn.observe_workers", &l.ObserveWorkers)
	d.str("learn.apply_model", &l.ApplyModel)
	d.path("learn.skills", &l.Skills)
	d.path("learn.bin", &l.Bin)
	d.path("learn.settings", &l.Settings)
	d.str("learn.review", &l.Review)
	if d.err == nil && l.Review == "inbox" {
		// This review channel was removed; branch reviews locally too, and
		// needs no remote and no gh.
		d.fail("learn.review", "learn.review %q was removed; use \"branch\" for a local branch with no remote, or \"pr\"", l.Review)
	}
	d.str("learn.check", &l.Check)
	d.str("learn.evidence_trailer", &l.EvidenceTrailer)
	d.num("learn.repeat_evidence_sessions", &l.RepeatEvidenceSessions)
	d.flag("learn.replay", &l.Replay)
	d.list("learn.evidence", "an array of strings", "an array of strings", func(_ int, v string) bool {
		l.Evidence = append(l.Evidence, v)
		return true
	})
}

func (d *decoder) review(s *Settings) {
	r := &s.Review
	d.list("review.assignees", "an array of strings: the logins to assign", "an array of strings", func(_ int, v string) bool {
		if v == "" || strings.ContainsAny(v, " \t@") {
			d.fail("review.assignees", "review.assignees %q isn't a login; write it bare, like \"you\"", v)
			return false
		}
		r.Assignees = append(r.Assignees, v)
		return true
	})
	const command = "review.credentials.command"
	d.list(command, "an array of strings: the program, then its arguments", "an array of strings", func(i int, v string) bool {
		if i == 0 {
			v = ExpandHome(v, d.home)
		}
		r.Credentials.Command = append(r.Credentials.Command, v)
		return true
	})
	if _, set := d.c.Get(command); set && d.err == nil && (len(r.Credentials.Command) == 0 || r.Credentials.Command[0] == "") {
		d.fail(command, "review.credentials.command names no program; delete the key to use the machine's own gh login")
	}
	if v, ok := d.c.Get("review.credentials.timeout"); ok && d.err == nil {
		tv, sok := v.(string)
		if !sok {
			d.err = d.c.typeErr("review.credentials.timeout", "a duration string like \"30s\"", v)
		} else if t, perr := time.ParseDuration(tv); perr != nil || t <= 0 {
			d.fail("review.credentials.timeout", "review.credentials.timeout %q isn't a positive duration like \"30s\"", tv)
		} else {
			r.Credentials.Timeout = t
		}
	}
}

func (d *decoder) keep(s *Settings) {
	d.path("keep.bin", &s.Keep.Bin)
	d.list("keep.targets", "an array of strings", "an array of strings", func(_ int, v string) bool {
		s.Keep.Targets = append(s.Keep.Targets, v)
		return true
	})
	d.list("keep.public", "an array of strings", "an array of strings", func(_ int, v string) bool {
		s.Keep.Public = append(s.Keep.Public, ExpandHome(v, d.home))
		return true
	})
}

// learnPaths checks learn.observe_workers' bounds and reads the learn
// lists that repo notes are checked against.
func (d *decoder) learnPaths(s *Settings) {
	l := &s.Learn
	if d.err == nil && (l.ObserveWorkers < MinObserveWorkers || l.ObserveWorkers > MaxObserveWorkers) {
		d.fail("learn.observe_workers", "learn.observe_workers must be %d to %d, got %d", MinObserveWorkers, MaxObserveWorkers, l.ObserveWorkers)
	}
	d.list("learn.targets", "an array of strings", "an array of strings", func(_ int, v string) bool {
		l.Targets = append(l.Targets, ExpandHome(v, d.home))
		return true
	})
	d.list("learn.repos", "an array of strings", "an array of strings", func(_ int, v string) bool {
		l.Repos = append(l.Repos, ExpandHome(v, d.home))
		return true
	})
	if d.err == nil && l.RepoNotes != "" {
		d.err = d.c.checkRepoNotes(s)
	}
}

func (d *decoder) extensions(s *Settings) {
	for _, name := range d.c.tableNames("extensions") {
		key := "extensions." + name
		if v, _ := d.c.Get(key); d.err == nil && s.Extensions == nil {
			if _, ok := v.([]any); ok {
				s.Extensions = map[string][]string{}
			}
		}
		d.list(key, "an array of file paths", "an array of file paths", func(_ int, v string) bool {
			s.Extensions[name] = append(s.Extensions[name], ExpandHome(v, d.home))
			return true
		})
	}
}

// efforts checks each step's effort is a level the runner takes.
func (d *decoder) efforts(s *Settings) {
	l := &s.Learn
	for _, e := range []struct{ key, level string }{
		{"learn.observe_effort", l.ObserveEffort}, {"learn.propose_effort", l.ProposeEffort}, {"learn.apply_effort", l.ApplyEffort},
	} {
		if levels := Efforts(l.Runner); d.err == nil && e.level != "" && !slices.Contains(levels, e.level) {
			d.fail(e.key, "%s %q is not an effort level the %s runner takes; want one of %s, or leave it unset for the harness default",
				e.key, e.level, l.Runner, strings.Join(levels, ", "))
		}
	}
}

func (d *decoder) jobs(s *Settings) {
	for _, name := range d.c.tableNames("recur.jobs") {
		j := Job{Name: name}
		enabled := DefaultJobEnabled
		base := "recur.jobs." + name
		d.str(base+".schedule", &j.Schedule)
		d.str(base+".command", &j.Command)
		d.flag(base+".enabled", &enabled)
		j.Source, _ = d.c.Origin(base + ".command")
		if !enabled {
			s.Recur.Off[name] = j
			continue
		}
		if d.err == nil && j.Schedule == "" {
			d.fail(base+".command", "job %q has no schedule", name)
		}
		if d.err == nil && j.Command == "" {
			d.fail(base+".schedule", "job %q has no command", name)
		}
		s.Recur.Jobs[name] = j
	}
}

// The bounds on learn.observe_workers: at least one, and few enough that the
// harness's rate limits aren't the thing being tested.
const (
	MinObserveWorkers = 1
	MaxObserveWorkers = 32
)

func (c *Config) boolKey(key string, dst *bool, err *error) {
	if v, ok := c.Get(key); ok && *err == nil {
		bv, bok := v.(bool)
		if !bok {
			*err = c.typeErr(key, "a bool", v)
			return
		}
		*dst = bv
	}
}

// TypeError is a key whose value has the wrong type.
type TypeError struct {
	Origin    Origin
	Key, Want string
	Got       any
}

func (e *TypeError) Error() string {
	return fmt.Sprintf("%s: %s wants %s, got %T", e.Origin, e.Key, e.Want, e.Got)
}

func (c *Config) typeErr(key, want string, got any) error {
	o, _ := c.Origin(key)
	return &TypeError{Origin: o, Key: key, Want: want, Got: got}
}

func (c *Config) tableNames(prefix string) []string {
	v, ok := c.Get(prefix)
	if !ok {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}
