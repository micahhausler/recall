// Package config loads recall's layered TOML config and writes it for
// `config get|set|show`.
//
// Files: the base config (default ~/.config/recall/config.toml, overridden by
// $RECALL_CONFIG), then every config.d/*.toml next to it in lexical order.
// Files deep-merge in order: tables merge key by key, and a later scalar or
// array replaces an earlier one whole. Every merged value remembers the file
// and line it came from, so errors and `config show` can name them.
//
// harness.go is the table of what recall knows about each harness before
// any config: its CLI, paths, trailer, models, whether its session-start
// hook loads repo notes, and whether it has a price. prices.json is the only
// place a model price lives: per provider, its pricing page and the date
// checked, and per model name recall passes to the CLI, USD per million
// tokens or Kiro credits per call, and nothing for Codex, which reports
// no price. hack/prices refreshes prices.json. examples_test.go
// holds config.reference.toml and config.example.toml to the schema and to
// Fresh.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// Origin is where a merged value was set.
type Origin struct {
	File string
	Line int
}

func (o Origin) String() string {
	if o.Line == 0 {
		return o.File
	}
	return fmt.Sprintf("%s:%d", o.File, o.Line)
}

// Config is the merged view of every config file.
type Config struct {
	// Base is the base config path; config.d sits next to it.
	Base   string
	values map[string]any
	origin map[string]Origin
	// tables is where each table was first declared.
	tables   map[string]Origin
	warnings []Warning
	// trees is each file's own values, by path, lines each file's key
	// lines, and files the load order.
	trees map[string]map[string]any
	lines map[string]map[string]int
	files []string
}

// EnvVar names the base config file, overriding the default path; the
// recur schedulers write it into every job's environment, so a renamed
// variable would strand scheduled runs on the wrong config.
const EnvVar = "RECALL_CONFIG"

// DefaultBase is the base config path: $RECALL_CONFIG, or
// <home>/.config/recall/config.toml.
func DefaultBase(home string) string {
	if p := os.Getenv(EnvVar); p != "" {
		return p
	}
	return filepath.Join(home, ".config", "recall", "config.toml")
}

// Files lists the config files in merge order: the base (if present), then
// every config.d/*.toml next to it that isn't hidden, sorted. A missing
// config.d is fine.
func Files(base string) ([]string, error) {
	var files []string
	if _, err := os.Stat(base); err == nil {
		files = append(files, base)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	dir := filepath.Join(filepath.Dir(base), "config.d")
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		// an editor's lock or an AppleDouble file is hidden
		if name := e.Name(); strings.HasSuffix(name, ".toml") && !strings.HasPrefix(name, ".") {
			files = append(files, filepath.Join(dir, name))
		}
	}
	return files, nil
}

// Load reads and merges the base config and its drop-ins.
func Load(base string) (*Config, error) { return load(base, nil) }

// load is Load with overlay's bytes read in place of those files.
func load(base string, overlay map[string][]byte) (*Config, error) {
	files, err := Files(base)
	if err != nil {
		return nil, err
	}
	for f := range overlay {
		if !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	if len(overlay) > 0 && len(files) > 1 {
		first := files[0] == base
		rest := files
		if first {
			rest = files[1:]
		}
		sort.Strings(rest)
	}
	c := &Config{Base: base, values: map[string]any{}, origin: map[string]Origin{}, tables: map[string]Origin{}, trees: map[string]map[string]any{}, lines: map[string]map[string]int{}, files: files}
	for _, f := range files {
		data, ok := overlay[f]
		if !ok {
			data, err = os.ReadFile(f)
			if err != nil {
				return nil, err
			}
		}
		var tree map[string]any
		if err := toml.Unmarshal(data, &tree); err != nil {
			var de *toml.DecodeError
			if errors.As(err, &de) {
				row, _ := de.Position()
				return nil, fmt.Errorf("%s:%d: %s", f, row, de.Error())
			}
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		c.trees[f] = tree
		lines := keyLines(data)
		c.lines[f] = lines
		recordTables(tree, c.tables, f, lines, "")
		mergeInto(c.values, tree, c.origin, f, lines, "")
	}
	warnings, err := c.validate()
	if err != nil {
		return nil, err
	}
	order := map[string]int{}
	for i, f := range files {
		order[f] = i
	}
	sort.SliceStable(warnings, func(i, j int) bool {
		a, b := warnings[i].Origin, warnings[j].Origin
		if a.File != b.File {
			return order[a.File] < order[b.File]
		}
		return a.Line < b.Line
	})
	c.drop(warnings)
	c.warnings = warnings
	return c, nil
}

// mergeInto deep-merges src into dst. Tables merge key by key; anything else
// replaces the earlier value whole, clearing origins under it.
func mergeInto(dst, src map[string]any, origins map[string]Origin, file string, lines map[string]int, prefix string) {
	for k, v := range src {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		sv, srcIsMap := v.(map[string]any)
		dv, dstIsMap := dst[k].(map[string]any)
		if srcIsMap && dstIsMap {
			mergeInto(dv, sv, origins, file, lines, path)
			continue
		}
		if !srcIsMap || dstIsMap || dst[k] != nil {
			// Replacing a subtree: drop its stale origins.
			for o := range origins {
				if o == path || strings.HasPrefix(o, path+".") {
					delete(origins, o)
				}
			}
		}
		dst[k] = v
		recordOrigins(v, origins, file, lines, path)
	}
}

func recordOrigins(v any, origins map[string]Origin, file string, lines map[string]int, path string) {
	if m, ok := v.(map[string]any); ok {
		for k, mv := range m {
			recordOrigins(mv, origins, file, lines, path+"."+k)
		}
		return
	}
	origins[path] = Origin{File: file, Line: lines[path]}
}

// recordTables records where each table in one file's tree is declared,
// keeping the first file's.
func recordTables(tree map[string]any, tables map[string]Origin, file string, lines map[string]int, prefix string) {
	for k, v := range tree {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if _, seen := tables[path]; !seen {
			tables[path] = Origin{File: file, Line: lines["["+path+"]"]}
		}
		recordTables(m, tables, file, lines, path)
	}
}

// TableOrigin returns where a table was declared: its header's line, or
// the file alone for a table only dotted keys made.
func (c *Config) TableOrigin(key string) (Origin, bool) {
	o, ok := c.tables[key]
	return o, ok
}

// Get returns the merged value at a dotted key: a scalar, []any, or
// map[string]any for a table.
func (c *Config) Get(key string) (any, bool) {
	cur := any(c.values)
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// Origin returns where a merged leaf value was set.
func (c *Config) Origin(key string) (Origin, bool) {
	o, ok := c.origin[key]
	return o, ok
}

// Leaves returns every merged leaf key, sorted.
func (c *Config) Leaves() []string {
	keys := make([]string, 0, len(c.origin))
	for k := range c.origin {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
