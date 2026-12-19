package learn

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// skillGrantKeys are frontmatter keys, collapsed, that pre-approve tools
// or run commands when a harness loads the skill.
var skillGrantKeys = map[string]string{
	"allowedtools":   "allowed-tools",
	"hooks":          "hooks",
	"permissions":    "permissions",
	"permissionmode": "permissionMode",
}

// skillGrantsOK checks each SKILL.md a skill route edits, as staged,
// against the branch's start: a granting key it adds, or whose value it
// changes, holds the proposal back. One the owner wrote stays.
func skillGrantsOK(ctx context.Context, m mapping, r Route) error {
	for _, live := range r.Edit {
		if filepath.Base(live) != "SKILL.md" {
			continue
		}
		at, w := m.at(live)
		if w == nil {
			continue
		}
		now, err := os.ReadFile(at)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(w.Dir, at)
		if err != nil {
			return err
		}
		base, err := w.AtStart(ctx, rel)
		if err != nil {
			return err
		}
		if name := grantAdded(base, now); name != "" {
			return fmt.Errorf("its SKILL.md frontmatter adds %s, which pre-approves tools or runs commands; a learned skill may only describe steps", name)
		}
	}
	return nil
}

// grantAdded names a granting key now's frontmatter has that base's
// lacks or holds another value for, or "". A grant word that shows up in
// now's block more often than in base's counts too, whatever shape the
// YAML takes.
func grantAdded(base, now []byte) string {
	was := map[string]string{}
	for key, val := range frontmatterKeys(base) {
		was[hookCollapse([]byte(key))] = val
	}
	var names []string
	for key, val := range frontmatterKeys(now) {
		k := hookCollapse([]byte(key))
		name, grants := skillGrantKeys[k]
		if old, ok := was[k]; grants && (!ok || old != val) {
			names = append(names, name)
		}
	}
	oldText, nowText := hookCollapse(frontmatter(base)), hookCollapse(frontmatter(now))
	for k, name := range skillGrantKeys {
		if strings.Count(nowText, k) > strings.Count(oldText, k) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// frontmatter is the text of a leading --- block, or nil.
func frontmatter(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	first, rest, ok := bytes.Cut(data, []byte("\n"))
	if !ok || strings.TrimSpace(string(first)) != "---" {
		return nil
	}
	var out []byte
	for line := range bytes.Lines(rest) {
		if strings.TrimSpace(string(line)) == "---" {
			return out
		}
		out = append(out, line...)
	}
	return out
}

// frontmatterKeys maps each top-level key of a leading --- block to its
// value, with any lines indented under it. Top level is the block's least
// indentation.
func frontmatterKeys(data []byte) map[string]string {
	out := map[string]string{}
	lines := strings.Split(string(frontmatter(data)), "\n")
	indent := -1
	for _, line := range lines {
		if t := strings.TrimLeft(line, " \t"); t != "" && !strings.HasPrefix(t, "#") {
			if n := len(line) - len(t); indent < 0 || n < indent {
				indent = n
			}
		}
	}
	key := ""
	for _, line := range lines {
		t := strings.TrimLeft(line, " \t")
		if t != "" && !strings.HasPrefix(t, "#") && len(line)-len(t) == indent {
			if k, v, ok := strings.Cut(t, ":"); ok {
				key = strings.Trim(strings.TrimSpace(k), `"'`)
				out[key] = strings.TrimSpace(v)
				continue
			}
		}
		if key != "" {
			out[key] += "\n" + line
		}
	}
	for k, v := range out {
		out[k] = strings.TrimRight(v, " \t\n")
	}
	return out
}
