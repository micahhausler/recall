package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/credential"
)

// Settings decodes the merged config into the typed view. home expands ~ in
// paths and hostname fills the host default.
func (c *Config) Settings(home, hostname string) (*Settings, error) {
	s := defaultSettings(home, hostname)
	d := &decoder{c: c, home: home}
	d.scalars(s)
	d.host(s)
	d.store(s)
	d.list("lint.ignore", func(_ int, v string) bool {
		s.Lint.Ignore = append(s.Lint.Ignore, ExpandHome(v, home))
		return d.guarded("lint.ignore", v)
	})
	d.learn(s)
	d.review(s)
	d.reviewRepos(s)
	d.keep(s)
	d.learnPaths(s)
	d.list("recur.env", func(_ int, v string) bool {
		s.Recur.Env = append(s.Recur.Env, v)
		return true
	})
	d.extensions(s)
	d.harnesses(s)
	c.harnessDefaults(s, home)
	d.efforts(s)
	d.jobs(s, "")
	if d.err != nil {
		return nil, d.err
	}
	return s, nil
}

// RunSettings is Settings for a scheduled run of one job: recur.env and
// that job are read, and every other key keeps its default. The job's
// command reads the rest, in the environment recur.env gives it.
func (c *Config) RunSettings(home, hostname, job string) (*Settings, error) {
	s := defaultSettings(home, hostname)
	d := &decoder{c: c, home: home}
	d.list("recur.env", func(_ int, v string) bool {
		s.Recur.Env = append(s.Recur.Env, v)
		return true
	})
	d.jobs(s, job)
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
			Path: DefaultStorePath(home),
		},
		Archive:   ArchiveSettings{Redact: true},
		Harnesses: map[string]HarnessSettings{},
		Keep:      KeepSettings{Bin: filepath.Join(home, "bin")},
		Recur:     RecurSettings{Jobs: map[string]Job{}, Off: map[string]Job{}},
		Review:    ReviewSettings{Credentials: CredentialSettings{Timeout: credential.DefaultTimeout}},
		// The runner, models, targets, skills, and evidence trailer follow
		// the enabled harnesses, so harnessDefaults fills them in.
		Learn: LearnSettings{
			RetireDays:     DefaultRetireDays,
			ObserveWorkers: 4,
			Bin:            filepath.Join(home, "bin"),
			Review:         "pr",
		},
	}
}

// DefaultStoreDir is the fs store's directory under home.
const DefaultStoreDir = "recall-store"

// DefaultStorePath is the fs store's directory when store.path is unset.
func DefaultStorePath(home string) string { return filepath.Join(home, DefaultStoreDir) }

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
			d.err = d.c.typeErr(key, v)
			return
		}
		*dst = sv
	}
}

func (d *decoder) num(key string, dst *int) {
	if v, ok := d.c.Get(key); ok && d.err == nil {
		iv, ok := v.(int64)
		if !ok {
			d.err = d.c.typeErr(key, v)
			return
		}
		*dst = int(iv)
	}
}

// path reads a path key; an empty value stays empty.
func (d *decoder) path(key string, dst *string) {
	d.str(key, dst)
	if v, set := d.c.Get(key); set && v != "" && !d.guarded(key, *dst) {
		return
	}
	*dst = ExpandHome(*dst, d.home)
}

func (d *decoder) flag(key string, dst *bool) { d.c.boolKey(key, dst, &d.err) }

// scalars decodes every key whose row names a field.
func (d *decoder) scalars(s *Settings) {
	for _, k := range schema {
		switch dst := k.field; {
		case dst == nil:
		case k.kind == Int:
			d.num(k.pattern, dst(s).(*int))
		case k.kind == Bool:
			d.flag(k.pattern, dst(s).(*bool))
		case k.kind == Path:
			d.path(k.pattern, dst(s).(*string))
		default:
			d.str(k.pattern, dst(s).(*string))
		}
	}
}

// list reads key as an array of strings and passes each element to add,
// which returns false to stop.
func (d *decoder) list(key string, add func(i int, v string) bool) {
	v, ok := d.c.Get(key)
	if !ok || d.err != nil {
		return
	}
	l, lok := v.([]any)
	if !lok {
		d.err = d.c.typeErr(key, v)
		return
	}
	for i, e := range l {
		ev, sok := e.(string)
		if !sok {
			d.err = d.c.elemErr(key, e)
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

// host refuses a set host that can't be one segment of a store key.
func (d *decoder) host(s *Settings) {
	if _, set := d.c.Get("host"); !set || d.err != nil {
		return
	}
	h := s.Host
	bad := h == "" || h == "." || h == ".." || strings.ContainsAny(h, `/\`)
	for _, r := range h {
		bad = bad || r < 0x20 || r == 0x7f
	}
	if bad {
		d.fail("host", "host %q can't name this machine in store keys; use a name without slashes or control characters, like \"laptop-a\"", h)
	}
}

func (d *decoder) store(s *Settings) {
	if d.err == nil && s.Store.Kind == "s3" && s.Store.S3.Bucket == "" {
		d.fail("store.kind", "store.kind is \"s3\" and store.s3.bucket is unset; name the bucket with recall config set store.s3.bucket <name>")
	}
}

func (d *decoder) learn(s *Settings) {
	l := &s.Learn
	if d.err == nil && l.Review == "inbox" {
		// This review channel was removed; branch reviews locally too, and
		// needs no remote and no gh.
		d.fail("learn.review", "learn.review %q was removed; use \"branch\" for a local branch with no remote, or \"pr\"", l.Review)
	}
	d.list("learn.evidence", func(_ int, v string) bool {
		l.Evidence = append(l.Evidence, v)
		return true
	})
}

func (d *decoder) review(s *Settings) {
	r := &s.Review
	d.list("review.assignees", func(_ int, v string) bool {
		if v == "" || strings.ContainsAny(v, " \t@") {
			d.fail("review.assignees", "review.assignees %q isn't a login; write it bare, like \"you\"", v)
			return false
		}
		r.Assignees = append(r.Assignees, v)
		return true
	})
	const command = "review.credentials.command"
	d.list(command, func(i int, v string) bool {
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
			d.err = d.c.typeErr("review.credentials.timeout", v)
		} else if t, perr := time.ParseDuration(tv); perr != nil || t <= 0 {
			d.fail("review.credentials.timeout", "review.credentials.timeout %q isn't a positive duration like \"30s\"", tv)
		} else {
			r.Credentials.Timeout = t
		}
	}
}

// reviewRepos checks each entry's shape; doctor checks the directories,
// since a shared config may name one this machine lacks.
func (d *decoder) reviewRepos(s *Settings) {
	first := map[string]string{} // work tree -> the entry that names it
	for _, name := range d.c.tableNames("review.repos") {
		var r ReviewRepo
		pathKey, gitDir := "review.repos."+name+".path", "review.repos."+name+".git_dir"
		d.path(pathKey, &r.Path)
		d.path(gitDir, &r.GitDir)
		if d.err != nil {
			return
		}
		tree := filepath.Clean(r.Path)
		switch {
		case r == ReviewRepo{}:
			continue
		case r.Path == "":
			d.fail(gitDir, "%s says where a checkout's git directory is, but not which checkout; set %s too", gitDir, pathKey)
		case !filepath.IsAbs(r.Path):
			d.fail(pathKey, "%s %q isn't an absolute path or one under ~", pathKey, r.Path)
		case r.GitDir != "" && !filepath.IsAbs(r.GitDir):
			d.fail(gitDir, "%s %q isn't an absolute path or one under ~", gitDir, r.GitDir)
		case first[tree] != "":
			d.fail(pathKey, "%s names the same directory as review.repos.%s.path", pathKey, first[tree])
		}
		if d.err != nil {
			return
		}
		first[tree] = name
		if s.Review.Repos == nil {
			s.Review.Repos = map[string]ReviewRepo{}
		}
		s.Review.Repos[name] = r
	}
}

func (d *decoder) keep(s *Settings) {
	d.list("keep.targets", func(_ int, v string) bool {
		s.Keep.Targets = append(s.Keep.Targets, v)
		return true
	})
	d.list("keep.public", func(_ int, v string) bool {
		s.Keep.Public = append(s.Keep.Public, ExpandHome(v, d.home))
		return d.guarded("keep.public", v)
	})
}

// learnPaths checks learn.observe_workers' bounds and learn.retire_days'
// sign, and reads the learn lists that repo notes are checked against.
func (d *decoder) learnPaths(s *Settings) {
	l := &s.Learn
	if d.err == nil && (l.ObserveWorkers < MinObserveWorkers || l.ObserveWorkers > MaxObserveWorkers) {
		d.fail("learn.observe_workers", "learn.observe_workers must be %d to %d, got %d", MinObserveWorkers, MaxObserveWorkers, l.ObserveWorkers)
	}
	if d.err == nil && l.RetireDays < 0 {
		d.fail("learn.retire_days", "learn.retire_days can't be negative, got %d", l.RetireDays)
	}
	if l.RetireDays == 0 {
		l.RetireDays = DefaultRetireDays
	}
	d.list("learn.targets", func(_ int, v string) bool {
		l.Targets = append(l.Targets, ExpandHome(v, d.home))
		return d.guarded("learn.targets", v)
	})
	d.list("learn.repos", func(_ int, v string) bool {
		l.Repos = append(l.Repos, ExpandHome(v, d.home))
		return d.guarded("learn.repos", v)
	})
	if raw, _ := d.c.Get("learn.repo_notes"); d.err == nil && raw != nil && raw != "" {
		if text, _ := raw.(string); d.guarded("learn.repo_notes", text) {
			d.err = d.c.checkRepoNotes(s)
		}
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
		d.list(key, func(_ int, v string) bool {
			s.Extensions[name] = append(s.Extensions[name], ExpandHome(v, d.home))
			return d.guarded(key, v)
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

// jobs decodes the declared jobs, or the one named only.
func (d *decoder) jobs(s *Settings, only string) {
	for _, name := range d.c.tableNames("recur.jobs") {
		if only != "" && name != only {
			continue
		}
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

// DefaultRetireDays is learn.retire_days when unset or 0.
const DefaultRetireDays = 90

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
			*err = c.typeErr(key, v)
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

// typeErr is key holding got, which isn't the kind its row names.
func (c *Config) typeErr(key string, got any) error {
	want, _ := wants(key)
	o, _ := c.Origin(key)
	return &TypeError{Origin: o, Key: key, Want: want, Got: got}
}

// elemErr is an element of the array at key that isn't a string.
func (c *Config) elemErr(key string, got any) error {
	_, each := wants(key)
	o, _ := c.Origin(key)
	return &TypeError{Origin: o, Key: key, Want: each, Got: got}
}

// checkKinds returns the first merged leaf, by key, whose value isn't the
// kind its row names.
func (c *Config) checkKinds() error {
	var nodes []node
	walk(c.values, nil, &nodes)
	keys := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if !n.table {
			keys = append(keys, strings.Join(n.segs, "."))
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		k, ok := specOf(key)
		if !ok {
			continue
		}
		v, _ := c.Get(key)
		switch k.kind {
		case Int:
			_, ok = v.(int64)
		case Bool:
			_, ok = v.(bool)
		case Strings, Paths, Command:
			l, lok := v.([]any)
			if !lok {
				return c.typeErr(key, v)
			}
			for _, e := range l {
				if _, sok := e.(string); !sok {
					return c.elemErr(key, e)
				}
			}
		default:
			_, ok = v.(string)
		}
		if !ok {
			return c.typeErr(key, v)
		}
	}
	return nil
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
