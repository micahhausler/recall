// Package codex reads OpenAI Codex CLI's rollout transcripts.
package codex

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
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

func (c *adapter) Sessions() ([]string, error) {
	files, err := harness.WalkFiles(c.source)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		if _, ok := c.SessionID(f.Rel); ok {
			out = append(out, filepath.Join(c.root(), filepath.FromSlash(f.Rel)))
		}
	}
	return out, nil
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

// ContextFiles is AGENTS.override.md when it exists, which Codex loads in
// place of AGENTS.md, else AGENTS.md.
func (c *adapter) ContextFiles() []string {
	for _, name := range []string{"AGENTS.override.md", "AGENTS.md"} {
		p := filepath.Join(c.root(), name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return []string{p}
		}
	}
	return nil
}

// Memories returns none: Codex's memory is off by default, and its
// Markdown layout isn't modeled.
func (c *adapter) Memories() ([]harness.Memory, error) { return nil, nil }

// skillRE finds a path ending /<name>/SKILL.md in a command.
var skillRE = regexp.MustCompile(`([^\s'"=]*/([^/\s'"]+))/SKILL\.md(?:$|[\s'";|&)])`)

// pluginSkillRE is a plugin's skill directory in Codex's plugin cache,
// plugins/cache/<marketplace>/<plugin>/<version>/skills/<skill>.
var pluginSkillRE = regexp.MustCompile(`/plugins/cache/[^/]+/([^/]+)/[^/]+/skills/[^/]+$`)

// skillRead is the skill a command reads, by its SKILL.md path. A plugin's
// skill is <plugin>:<skill>, as Codex names it.
func skillRead(command string) (name, dir string, ok bool) {
	m := skillRE.FindStringSubmatch(command)
	if m == nil {
		return "", "", false
	}
	name, dir = m[2], m[1]
	if p := pluginSkillRE.FindStringSubmatch(dir); p != nil {
		name = p[1] + ":" + name
	}
	return name, dir, true
}

// typedPrompt is the text of a user message a person typed, or "" for one
// Codex wrote: every content kind is user.text, or, in a rollout from
// before content kinds, the text doesn't open with a tag.
func typedPrompt(text string, kinds []string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if len(kinds) > 0 {
		for _, k := range kinds {
			if k != "user.text" {
				return ""
			}
		}
		return text
	}
	if strings.HasPrefix(text, "<") {
		return ""
	}
	return text
}
