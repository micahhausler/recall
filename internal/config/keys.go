package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Kind is the TOML shape a key's value takes.
type Kind int

const (
	String Kind = iota
	Int
	Bool
	// Path is a string, home-expanded.
	Path
	// Strings is an array of strings.
	Strings
	// Paths is an array of strings, each a path.
	Paths
	// Duration is a duration string.
	Duration
	// Command is an array of strings: the program, then its arguments.
	Command
)

// phrase names the kind in a type error.
func (k Kind) phrase() string {
	switch k {
	case Int:
		return "an integer"
	case Bool:
		return "a bool"
	case Strings, Paths:
		return "an array of strings"
	case Duration:
		return `a duration string like "30s"`
	case Command:
		return "an array of strings: the program, then its arguments"
	}
	return "a string"
}

// keySpec is one allowed leaf key; * in pattern matches one name segment.
type keySpec struct {
	pattern string
	kind    Kind
	// want overrides the kind's phrase in a type error.
	want string
	// field is where a scalar decodes to; nil for a key decoded by hand.
	field func(*Settings) any
}

// schema lists every allowed leaf key.
// A new key goes here, in config.reference.toml, and in Settings.
var schema = []keySpec{
	{pattern: "host", field: func(s *Settings) any { return &s.Host }},
	{pattern: "store.kind", field: func(s *Settings) any { return &s.Store.Kind }},
	{pattern: "store.path", kind: Path, field: func(s *Settings) any { return &s.Store.Path }},
	{pattern: "store.s3.profile", field: func(s *Settings) any { return &s.Store.S3.Profile }},
	{pattern: "store.s3.region", field: func(s *Settings) any { return &s.Store.S3.Region }},
	{pattern: "store.s3.bucket", field: func(s *Settings) any { return &s.Store.S3.Bucket }},
	{pattern: "store.s3.endpoint", field: func(s *Settings) any { return &s.Store.S3.Endpoint }},
	{pattern: "archive-chats.redact", kind: Bool, field: func(s *Settings) any { return &s.Archive.Redact }},
	{pattern: "harness.*.source", kind: Path},
	{pattern: "harness.*.enabled", kind: Bool},
	{pattern: "harness.*.format"},
	{pattern: "harness.*.import.command", kind: Command},
	{pattern: "harness.*.import.timeout", kind: Duration, want: `a duration string like "10m"`},
	{pattern: "recur.env", kind: Strings},
	{pattern: "recur.cron_tz", field: func(s *Settings) any { return &s.Recur.CronTZ }},
	{pattern: "recur.jobs.*.schedule"},
	{pattern: "recur.jobs.*.command"},
	{pattern: "recur.jobs.*.enabled", kind: Bool},
	{pattern: "learn.runner", field: func(s *Settings) any { return &s.Learn.Runner }},
	{pattern: "learn.observe_model", field: func(s *Settings) any { return &s.Learn.ObserveModel }},
	{pattern: "learn.observe_effort", field: func(s *Settings) any { return &s.Learn.ObserveEffort }},
	{pattern: "learn.propose_model", field: func(s *Settings) any { return &s.Learn.ProposeModel }},
	{pattern: "learn.propose_effort", field: func(s *Settings) any { return &s.Learn.ProposeEffort }},
	{pattern: "learn.targets", kind: Paths},
	{pattern: "learn.repos", kind: Paths},
	{pattern: "learn.repo_notes", kind: Path, field: func(s *Settings) any { return &s.Learn.RepoNotes }},
	{pattern: "learn.retire_days", kind: Int, field: func(s *Settings) any { return &s.Learn.RetireDays }},
	{pattern: "learn.budget", kind: Int, field: func(s *Settings) any { return &s.Learn.Budget }},
	{pattern: "learn.observe_workers", kind: Int, field: func(s *Settings) any { return &s.Learn.ObserveWorkers }},
	{pattern: "learn.apply_model", field: func(s *Settings) any { return &s.Learn.ApplyModel }},
	{pattern: "learn.apply_effort", field: func(s *Settings) any { return &s.Learn.ApplyEffort }},
	{pattern: "learn.skills", kind: Path, field: func(s *Settings) any { return &s.Learn.Skills }},
	{pattern: "learn.bin", kind: Path, field: func(s *Settings) any { return &s.Learn.Bin }},
	{pattern: "learn.settings", kind: Path, field: func(s *Settings) any { return &s.Learn.Settings }},
	{pattern: "learn.review", field: func(s *Settings) any { return &s.Learn.Review }},
	{pattern: "learn.check", field: func(s *Settings) any { return &s.Learn.Check }},
	{pattern: "learn.repeat_evidence_sessions", kind: Int, field: func(s *Settings) any { return &s.Learn.RepeatEvidenceSessions }},
	{pattern: "learn.replay", kind: Bool, field: func(s *Settings) any { return &s.Learn.Replay }},
	{pattern: "learn.evidence", kind: Strings},
	{pattern: "learn.evidence_trailer", field: func(s *Settings) any { return &s.Learn.EvidenceTrailer }},
	{pattern: "lint.ignore", kind: Paths},
	{pattern: "keep.targets", kind: Paths},
	{pattern: "keep.bin", kind: Path, field: func(s *Settings) any { return &s.Keep.Bin }},
	{pattern: "keep.public", kind: Paths},
	{pattern: "review.assignees", kind: Strings, want: "an array of strings: the logins to assign"},
	{pattern: "review.credentials.command", kind: Command},
	{pattern: "review.credentials.timeout", kind: Duration},
	{pattern: "review.repos.*.path", kind: Path},
	{pattern: "review.repos.*.git_dir", kind: Path},
	{pattern: "extensions.*", kind: Paths, want: "an array of file paths"},
}

// Patterns is every allowed leaf key, * matching one name segment.
func Patterns() []string {
	out := make([]string, len(schema))
	for i, k := range schema {
		out[i] = k.pattern
	}
	return out
}

// KindOf is the kind of a key, or of the pattern that names it.
func KindOf(key string) (Kind, bool) {
	if k, ok := specOf(key); ok {
		return k.kind, true
	}
	return 0, false
}

// specOf is the row for a key, or for a pattern.
func specOf(key string) (keySpec, bool) {
	for _, k := range schema {
		if matches(k.pattern, key) {
			return k, true
		}
	}
	return keySpec{}, false
}

// wants is what a type error says key wants, and each element of it.
func wants(key string) (want, each string) {
	k, _ := specOf(key)
	want = k.want
	if want == "" {
		want = k.kind.phrase()
	}
	each, _, _ = strings.Cut(want, ":")
	return want, each
}

func matches(pattern, key string) bool {
	ps, ks := strings.Split(pattern, "."), strings.Split(key, ".")
	if len(ps) != len(ks) {
		return false
	}
	for i := range ps {
		if ps[i] != "*" && ps[i] != ks[i] {
			return false
		}
	}
	return true
}

// Warning is a key the schema doesn't know, which the load ignored.
type Warning struct {
	Key    string
	Origin Origin
	// Replacement says what replaces a removed key; empty when recall knows none.
	Replacement string
	// Since is the release that removed or renamed the key, like 0.5.0.
	Since string
	// RenamedTo is a renamed key's new name, and Value its value.
	RenamedTo string
	Value     any
	segs      []string
	table     bool // an empty table, not a leaf
}

func (w Warning) String() string {
	what := "key"
	if w.table {
		what = "table"
	}
	if w.Replacement != "" {
		return fmt.Sprintf("%s: %s, ignored; %s", w.Origin, removedNote(w.Key, w.RenamedTo, w.Since), w.Replacement)
	}
	if quoted(w.segs) && (allowed(w.Key) || knownTable(w.Key)) {
		return fmt.Sprintf("%s: quoted %s name %q is one name, not the key it spells, ignored; write it without quotes", w.Origin, what, w.Key)
	}
	return fmt.Sprintf("%s: unknown %s %q, ignored", w.Origin, what, w.Key)
}

func allowed(key string) bool {
	if removed(key) {
		return false
	}
	for _, k := range schema {
		if matches(k.pattern, key) {
			return true
		}
	}
	return false
}

// wrongShape reports a known leaf set to a table, or a known table set to
// a value.
func wrongShape(key string) string {
	ks := strings.Split(key, ".")
	for i := 1; i < len(ks); i++ {
		if allowed(strings.Join(ks[:i], ".")) {
			return fmt.Sprintf("%q is a value, not a table", strings.Join(ks[:i], "."))
		}
	}
	for _, k := range schema {
		ps := strings.Split(k.pattern, ".")
		if len(ps) > len(ks) && matches(strings.Join(ps[:len(ks)], "."), key) {
			return fmt.Sprintf("%q is a table, not a value", key)
		}
	}
	return ""
}

// knownTable reports a table path some schema key sits under.
func knownTable(key string) bool {
	ks := strings.Split(key, ".")
	for _, k := range schema {
		ps := strings.Split(k.pattern, ".")
		if len(ps) > len(ks) && matches(strings.Join(ps[:len(ks)], "."), key) {
			return true
		}
	}
	return false
}

// node is one merged leaf, or one empty table, by its key segments.
type node struct {
	segs  []string
	table bool
}

func walk(m map[string]any, prefix []string, out *[]node) {
	for k, v := range m {
		segs := append(append([]string{}, prefix...), k)
		sub, ok := v.(map[string]any)
		switch {
		case !ok:
			*out = append(*out, node{segs: segs})
		case len(sub) == 0:
			*out = append(*out, node{segs: segs, table: true})
		default:
			walk(sub, segs, out)
		}
	}
}

// validate returns a warning for each merged leaf key, or empty table,
// the schema doesn't know; a known key in the wrong shape is an error,
// naming the file and line that set it.
func (c *Config) validate() ([]Warning, error) {
	var nodes []node
	walk(c.values, nil, &nodes)
	sort.Slice(nodes, func(i, j int) bool {
		return strings.Join(nodes[i].segs, ".") < strings.Join(nodes[j].segs, ".")
	})
	var warnings []Warning
	for _, n := range nodes {
		key := strings.Join(n.segs, ".")
		origin := c.origin[key]
		if n.table {
			origin = c.tables[key]
		}
		if quoted(n.segs) {
			// one name holding a dot; it shares its dotted origin with the
			// key it spells, so find its own
			origin = c.exactOrigin(n.segs, n.table)
		} else if n.table && knownTable(key) || !n.table && allowed(key) {
			continue
		}
		msg := ""
		if !quoted(n.segs) {
			msg = wrongShape(key)
		}
		if n.table && allowed(key) && !quoted(n.segs) {
			msg = fmt.Sprintf("%q is a value, not a table", key)
		}
		if msg != "" {
			return nil, fmt.Errorf("%s: %s", origin, msg)
		}
		value := valueIn(c.trees[origin.File], n.segs)
		w := Warning{Key: key, Origin: origin, Value: value, segs: n.segs, table: n.table}
		if r, ok := removedRow(key); ok {
			w.Replacement, w.Since, w.RenamedTo = r.replacementFor(value), r.since, r.renamedTo(key)
		}
		warnings = append(warnings, w)
	}
	return warnings, nil
}

// quoted reports a key segment holding a dot, which only a quoted name has.
func quoted(segs []string) bool {
	return slices.ContainsFunc(segs, func(s string) bool { return strings.Contains(s, ".") })
}

// exactOrigin is where segs, compared segment by segment, was set: the
// last file holding a leaf there, or the first declaring the table.
func (c *Config) exactOrigin(segs []string, table bool) Origin {
	var o Origin
	for _, f := range c.files {
		v := valueIn(c.trees[f], segs)
		if v == nil {
			continue
		}
		if _, isMap := v.(map[string]any); isMap != table {
			continue
		}
		if table {
			return Origin{File: f, Line: c.lines[f]["["+segKey(segs)+"]"]}
		}
		o = Origin{File: f, Line: c.lines[f][segKey(segs)]}
	}
	return o
}

// valueIn is the value at segs in one file's tree.
func valueIn(tree map[string]any, segs []string) any {
	var v any = tree
	for _, s := range segs {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[s]
	}
	return v
}

// drop removes each warned key from the merged values, and any table it
// leaves empty, so Get, Leaves, and Settings never see it.
func (c *Config) drop(warnings []Warning) {
	for _, w := range warnings {
		delete(c.origin, w.Key)
		parts := w.segs
		if quoted(parts) {
			// the key a quoted name spells keeps its own origin
			defer c.restoreOrigin(w.Key, w.table)
		}
		maps := []map[string]any{c.values}
		for _, p := range parts[:len(parts)-1] {
			m, ok := maps[len(maps)-1][p].(map[string]any)
			if !ok {
				break
			}
			maps = append(maps, m)
		}
		if len(maps) != len(parts) {
			continue
		}
		delete(maps[len(maps)-1], parts[len(parts)-1])
		delete(c.tables, w.Key)
		for i := len(maps) - 1; i > 0 && len(maps[i]) == 0; i-- {
			delete(maps[i-1], parts[i-1])
			delete(c.tables, strings.Join(parts[:i], "."))
		}
	}
}

// restoreOrigin puts back the origin of the key a dropped quoted name
// spelled, when that key is set.
func (c *Config) restoreOrigin(key string, table bool) {
	segs := strings.Split(key, ".")
	v, ok := c.Get(key)
	if !ok {
		return
	}
	if _, isMap := v.(map[string]any); isMap {
		if table {
			c.tables[key] = c.exactOrigin(segs, true)
		}
		return
	}
	if !table {
		c.origin[key] = c.exactOrigin(segs, false)
	}
}

// Warnings lists the keys the load ignored, in file order.
func (c *Config) Warnings() []Warning {
	return c.warnings
}
