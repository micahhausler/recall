// Package codex reads OpenAI Codex CLI's rollout transcripts.
package codex

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
)

// New opens Codex's rollouts under ~/.codex/sessions, laid out as
// YYYY/MM/DD/rollout-<time>-<uuid>.jsonl. Each rollout carries its own
// working directory, so the adapter needs no metadata file.
func New(s config.HarnessSettings) (harness.Harness, error) {
	return &adapter{source: s.Source}, nil
}

type adapter struct {
	source string
}

func (c *adapter) Name() string      { return config.HarnessCodex }
func (c *adapter) SourceDir() string { return c.source }

// root is the Codex home, ~/.codex by default: the sessions directory's
// parent.
func (c *adapter) root() string { return filepath.Dir(c.source) }

func (c *adapter) WeekFiles(start, end time.Time) ([]string, error) {
	return harness.WeekFiles(c.source, start, end)
}

// rolloutRE is a rollout's file name; the uuid is the session id.
var rolloutRE = regexp.MustCompile(`^rollout-.*-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

// SessionID is the uuid at the end of rollout-<time>-<uuid>.jsonl.
func (c *adapter) SessionID(p string) (string, bool) {
	m := rolloutRE.FindStringSubmatch(path.Base(filepath.ToSlash(p)))
	if m == nil {
		return "", false
	}
	return m[1], true
}

func (c *adapter) Sessions() ([]harness.SessionFile, error) {
	return harness.SessionsUnder(c.source, c.root(), func(rel string) bool {
		_, ok := c.SessionID(rel)
		return ok
	})
}

func (c *adapter) ReadSessionFile(p, host string) ([]events.Event, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	session, _ := c.SessionID(p)
	return c.ReadSession(f, session, host)
}

// ContextFiles is AGENTS.override.md when it isn't blank, which Codex
// loads in place of AGENTS.md, else AGENTS.md.
func (c *adapter) ContextFiles() []string {
	if p := filepath.Join(c.root(), "AGENTS.override.md"); config.OverrideLoaded(p) {
		return []string{p}
	}
	p := filepath.Join(c.root(), "AGENTS.md")
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
		return []string{p}
	}
	return nil
}

// Memories returns none: Codex's memory is off by default, and its
// Markdown layout isn't modeled.
func (c *adapter) Memories() ([]harness.Memory, error) { return nil, nil }

// skillPathRE is a path ending /<name>/SKILL.md.
var skillPathRE = regexp.MustCompile(`^(.*/([^/]+))/SKILL\.md$`)

// pluginSkillRE is a plugin's skill directory in Codex's plugin cache,
// plugins/cache/<marketplace>/<plugin>/<version>/skills/<skill>.
var pluginSkillRE = regexp.MustCompile(`/plugins/cache/[^/]+/([^/]+)/[^/]+/skills/[^/]+$`)

// readCommands are the plain reads that open a skill.
var readCommands = map[string]bool{"cat": true, "bat": true, "batcat": true, "head": true, "tail": true,
	"less": true, "more": true, "nl": true, "sed": true}

// skillRef is a skill and the directory it was read from.
type skillRef struct{ name, dir string }

// skillReads are the skills a command reads, by their SKILL.md paths, in
// each simple command that is a plain read of that file: no in-place edit,
// no stdout into a file, and a name with no glob or variable. A plugin's
// skill is <plugin>:<skill>, as Codex names it.
func skillReads(command string) []skillRef {
	var out []skillRef
	for _, words := range simpleCommands(command) {
		out = append(out, skillReadsIn(words)...)
	}
	return out
}

func skillReadsIn(words []string) []skillRef {
	words = commandWords(words)
	if len(words) == 0 || !readCommands[path.Base(words[0])] {
		return nil
	}
	if path.Base(words[0]) == "sed" {
		for _, w := range words[1:] {
			if strings.HasPrefix(w, "--in-place") || !strings.HasPrefix(w, "--") && strings.HasPrefix(w, "-") && strings.ContainsAny(w, "iI") {
				return nil
			}
		}
	}
	var out []skillRef
	for _, w := range words[1:] {
		m := skillPathRE.FindStringSubmatch(w)
		if m == nil || strings.HasPrefix(w, "-") {
			continue
		}
		if strings.ContainsAny(m[1], "*?[]{}") || strings.Contains(m[2], "$") {
			return out
		}
		ref := skillRef{name: m[2], dir: m[1]}
		if p := pluginSkillRE.FindStringSubmatch(ref.dir); p != nil {
			ref.name = p[1] + ":" + ref.name
		}
		out = append(out, ref)
	}
	return out
}

// wrapperTags open the user messages Codex writes itself, in a rollout
// from before content kinds.
var wrapperTags = []string{"environment_context", "user_instructions", "user_shell_command", "turn_aborted",
	"subagent_notification", "skill", "INSTRUCTIONS", "user_action", "hook_prompt", "ide_context", "system-reminder"}

// opensTag reports whether text starts with <tag>, <tag/>, or <tag ...>.
func opensTag(text, tag string) bool {
	rest, ok := strings.CutPrefix(text, "<"+tag)
	return ok && (rest == "" || strings.ContainsRune(">/ \n", rune(rest[0])))
}

// imageTag reports whether a text item is the tag Codex puts around an
// attached image, which carries the user.text kind.
func imageTag(text string) bool {
	text = strings.TrimSpace(text)
	return text == "</image>" || opensTag(text, "image") && strings.HasSuffix(text, ">") && !strings.Contains(text, "\n")
}

// wrapped reports whether a text item is one Codex wrote: a wrapper tag,
// AGENTS.md's header, or an image tag.
func wrapped(text string) bool {
	text = strings.TrimSpace(text)
	if imageTag(text) || strings.HasPrefix(text, "# AGENTS.md instructions for ") {
		return true
	}
	for _, tag := range wrapperTags {
		if opensTag(text, tag) {
			return true
		}
	}
	return false
}

// typedPrompt is the text a person typed in a user message, or "" for a
// message Codex wrote: its user.text items, or, in a rollout from before
// content kinds or whose kinds don't line up with its items, its text
// items that aren't Codex's own wrappers. Attachments drop out.
func typedPrompt(content []contentItem, kinds []string) string {
	byKind := len(kinds) > 0 && len(kinds) == len(content)
	if len(kinds) > 0 && !slices.Contains(kinds, "user.text") {
		return ""
	}
	var parts []string
	for i, ci := range content {
		if ci.Type != "input_text" {
			continue
		}
		if byKind && (kinds[i] != "user.text" || imageTag(ci.Text)) || !byKind && wrapped(ci.Text) {
			continue
		}
		if t := strings.TrimSpace(ci.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}
