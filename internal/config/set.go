package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

// SetFile is the one drop-in `recall config set` writes. It sorts late in
// config.d, so its values win, and `config show` makes that visible. The
// -local suffix is the convention for machine-local drop-ins, so a dotfiles
// repo can ignore config.d/*.local.toml by pattern and sync the rest.
const SetFile = "90-set.local.toml"

const setHeader = `# Managed by recall: written by 'recall config set'.
# Values here win over earlier config files. Edit with 'recall config set',
# or move a value you want to own into your own config file.
`

// Set writes one dotted key to the tool-owned drop-in next to base, leaving
// every other file untouched. The raw value is decoded as a TOML value
// (so true, 42, 0.5, and ["a"] keep their types), except that a date or
// time, or a number or bool for a key that takes a string or path, is its
// raw text; anything that doesn't parse as a TOML value is a string.
func Set(base, key, raw string) (string, error) {
	return SetAll(base, []KV{{Key: key, Value: raw}})
}

// SetAll writes every key to the drop-in in one write, after checking
// each key's name and the merged config's value types.
func SetAll(base string, kvs []KV) (string, error) {
	for _, kv := range kvs {
		if err := checkKey(kv.Key); err != nil {
			return "", err
		}
	}
	target := filepath.Join(filepath.Dir(base), "config.d", SetFile)
	tree := map[string]any{}
	var mode os.FileMode = 0o644
	// A linked drop-in stays a link, even one whose target is missing.
	file, err := linkTarget(target)
	if err != nil {
		return "", err
	}
	if data, err := os.ReadFile(file); err == nil {
		if err := toml.Unmarshal(data, &tree); err != nil {
			return "", fmt.Errorf("%s: %w (fix or remove it; recall owns this file)", target, err)
		}
		fi, err := os.Stat(file)
		if err != nil {
			return "", err
		}
		mode = fi.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return "", err
	}

	for _, kv := range kvs {
		setLeaf(tree, strings.Split(kv.Key, "."), parseValue(kv.Key, kv.Value))
	}
	// Validate the would-be merged config before writing anything.
	seen := map[string]bool{}
	for _, kv := range kvs {
		if seen[kv.Key] {
			continue
		}
		seen[kv.Key] = true
		if err := validateTree(tree, target, kv.Key); err != nil {
			return "", err
		}
	}
	out, err := toml.Marshal(tree)
	if err != nil {
		return "", err
	}
	data := append([]byte(setHeader), out...)
	if err := checkTypes(base, target, data); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := replaceFile(file, data, mode); err != nil {
		return "", err
	}
	return target, nil
}

// linkTarget follows path's symlinks to the file they name, which may not
// exist yet.
func linkTarget(path string) (string, error) {
	for range 40 {
		fi, err := os.Lstat(path)
		if os.IsNotExist(err) || (err == nil && fi.Mode()&os.ModeSymlink == 0) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		to, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(path), to)
		}
		path = to
	}
	return "", fmt.Errorf("%s: too many links", path)
}

func checkKey(key string) error {
	if key == "" || strings.HasPrefix(key, ".") || strings.HasSuffix(key, ".") || strings.Contains(key, "..") {
		return fmt.Errorf("bad key %q", key)
	}
	for _, part := range strings.Split(key, ".") {
		if part == "" || strings.ContainsAny(part, " \t=#[]\"'") {
			return fmt.Errorf("bad key %q", key)
		}
	}
	return nil
}

// checkTypes refuses a wrong-typed value in the merged config with data as
// the drop-in; other problems wait for the next load.
func checkTypes(base, target string, data []byte) error {
	c, err := load(base, map[string][]byte{target: data})
	if err != nil {
		return nil
	}
	return c.checkKinds()
}

func setLeaf(tree map[string]any, path []string, value any) {
	if len(path) == 1 {
		tree[path[0]] = value
		return
	}
	sub, ok := tree[path[0]].(map[string]any)
	if !ok {
		sub = map[string]any{}
		tree[path[0]] = sub
	}
	setLeaf(sub, path[1:], value)
}

// parseValue decodes raw as a TOML value; a raw that isn't one, or that is
// a date or time, or a number or bool for a String or Path key, is a string.
func parseValue(key, raw string) any {
	var doc map[string]any
	if err := toml.Unmarshal([]byte("v = "+raw+"\n"), &doc); err == nil {
		if v, ok := doc["v"]; ok {
			switch v.(type) {
			case map[string]any, toml.LocalDate, toml.LocalTime, toml.LocalDateTime, time.Time:
				return raw
			case int64, float64, bool:
				if k, ok := KindOf(key); ok && (k == String || k == Path) {
					return raw
				}
			}
			return v
		}
	}
	return raw
}

// validateTree checks a single file's tree against the schema, and the
// key being set must be one the schema knows.
func validateTree(tree map[string]any, file, key string) error {
	origins := map[string]Origin{}
	mergeInto(map[string]any{}, tree, origins, file, nil, "")
	c := &Config{values: tree, origin: origins}
	if _, err := c.validate(); err != nil {
		return err
	}
	if !allowed(key) {
		if r, ok := removedRow(key); ok {
			return fmt.Errorf("%s; %s", removedNote(key, r.renamedTo(key), r.since), r.replacementFor(nil))
		}
		return fmt.Errorf("unknown key %q", key)
	}
	return nil
}
