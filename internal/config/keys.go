package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// schema lists every allowed leaf key; * matches one name segment.
// A new key goes here, in config.reference.toml, and in Settings.
var schema = []string{
	"host",
	"store.kind",
	"store.path",
	"store.s3.profile",
	"store.s3.region",
	"store.s3.bucket",
	"store.s3.endpoint",
	"archive-chats.redact",
	"harness.*.source",
	"harness.*.enabled",
	"harness.*.format",
	"harness.*.import.command",
	"harness.*.import.timeout",
	"recur.env",
	"recur.cron_tz",
	"recur.jobs.*.schedule",
	"recur.jobs.*.command",
	"recur.jobs.*.enabled",
	"learn.runner",
	"learn.observe_model",
	"learn.observe_effort",
	"learn.propose_model",
	"learn.propose_effort",
	"learn.targets",
	"learn.repos",
	"learn.repo_notes",
	"learn.retire_days",
	"learn.budget",
	"learn.observe_workers",
	"learn.apply_model",
	"learn.apply_effort",
	"learn.skills",
	"learn.bin",
	"learn.settings",
	"learn.review",
	"learn.check",
	"learn.repeat_evidence_sessions",
	"learn.replay",
	"learn.evidence",
	"learn.evidence_trailer",
	"lint.ignore",
	"keep.targets",
	"keep.bin",
	"keep.public",
	"review.assignees",
	"review.credentials.command",
	"review.credentials.timeout",
	"extensions.*",
}

// Patterns is every allowed leaf key, * matching one name segment.
func Patterns() []string { return slices.Clone(schema) }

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
	return fmt.Sprintf("%s: unknown %s %q, ignored", w.Origin, what, w.Key)
}

func allowed(key string) bool {
	if removed(key) {
		return false
	}
	for _, pattern := range schema {
		if matches(pattern, key) {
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
	for _, pattern := range schema {
		ps := strings.Split(pattern, ".")
		if len(ps) > len(ks) && matches(strings.Join(ps[:len(ks)], "."), key) {
			return fmt.Sprintf("%q is a table, not a value", key)
		}
	}
	return ""
}

// knownTable reports a table path some schema key sits under.
func knownTable(key string) bool {
	ks := strings.Split(key, ".")
	for _, pattern := range schema {
		ps := strings.Split(pattern, ".")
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
// the schema doesn't know; the removed encryption keys and a known key in
// the wrong shape are errors, naming the file and line that set them.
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
		if removedEncryptKey(key) {
			return nil, &RemovedEncryptError{Key: key, Origin: origin}
		}
		if n.table && knownTable(key) {
			continue
		}
		if !n.table && allowed(key) {
			continue
		}
		msg := wrongShape(key)
		if n.table && allowed(key) {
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

// Warnings lists the keys the load ignored, in file order.
func (c *Config) Warnings() []Warning {
	return c.warnings
}
