package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The harnesses recall has an adapter for. Code that branches on a harness
// names it through these.
const (
	HarnessClaude = "claude"
	HarnessCodex  = "codex"
	HarnessKiro   = "kiro"
	HarnessAgy    = "agy"
)

// FormatEvents is the harness.<name>.format of a harness whose transcripts
// are recall's own normalized events, one session per file, such as an
// import's (docs/import.md).
const FormatEvents = "events"

// Formats are the values harness.<name>.format takes: a known harness's
// transcript format, or recall's own events.
var Formats = append(append([]string{}, KnownHarnesses...), FormatEvents)

// ImportDir is an events harness's state directory, which holds its
// stored sessions.
func ImportDir(home, name string) string {
	return filepath.Join(StateDir(home), "import", name)
}

// reservedHarnesses are store prefixes recall writes for itself, which a
// harness name, being a prefix too, can't take.
var reservedHarnesses = []string{"analysis", "hits", "reviews", "ledger", "learn"}

// reservedHarness reports whether name is one of recall's own prefixes.
func reservedHarness(name string) bool {
	return slices.Contains(reservedHarnesses, name) || strings.HasPrefix(name, "evidence-")
}

// harnessDefaults is what recall knows about one harness before any config
// file says otherwise. Paths are elements under the owner's home.
type harnessDefaults struct {
	name string
	// cli is the binary its runner and its inventory exec.
	cli string
	// source is where it keeps transcripts.
	source []string
	// home is an additional harness home directory above source's parent
	// that holds credentials and state (e.g. ~/.gemini for agy).
	home []string
	// target is the context file it loads into every session.
	target []string
	// override, when OverrideLoaded, is loaded in place of target, so it
	// is the target.
	override []string
	// skills is where it loads the owner's own skills from.
	skills []string
	// skillDirs are the directories of the owner's skills it loads, for
	// the skill list when its CLI doesn't run; skills alone when empty.
	skillDirs [][]string
	// trailer is the commit trailer that marks its commits.
	trailer string
	// The models the loop asks its CLI for, by step.
	mapModel, reduceModel, applyModel string
	// efforts are the levels its CLI's --effort takes, lowest first.
	efforts []string
	// promptTokens is about how many tokens the CLI's own system prompt
	// adds to every headless call, before any context file; approximate.
	promptTokens int
	// loadsRepoNotes says its session-start hook adds the owner's notes for
	// the repo a session starts in (learn.repo_notes).
	loadsRepoNotes bool
	// unpriced says the harness doesn't report a price, so recall prices
	// none of its models.
	unpriced bool
	// retention is how many days it keeps a session before deleting it;
	// nil when it keeps them.
	retention func(home string) int
	// repoFiles are the context files it loads from a repo's root.
	repoFiles []string
	// repoRules is a repo's directory of path-scoped rules files.
	repoRules string
	// repoNested are the context file names it loads from a repo's
	// subdirectories.
	repoNested []string
	// repoSettings is a repo's settings file for it.
	repoSettings string
}

// harnesses is every harness recall knows, in the order init lists them
// and PrimaryHarness prefers them. A new harness is a constant, an entry
// here, an adapter listed under that constant in internal/harness/adapters,
// and a runner listed under it in internal/model/runners; cmd/recall's
// TestKnownHarnessesAreWired fails until all of them are there.
var harnesses = []harnessDefaults{
	{
		name:    HarnessClaude,
		cli:     "claude",
		source:  []string{".claude", "projects"},
		target:  []string{".claude", "CLAUDE.md"},
		skills:  []string{".claude", "skills"},
		trailer: "Co-Authored-By: Claude",
		// Measured on real sessions, haiku missed plain corrections that
		// sonnet caught, so the map runs on sonnet.
		mapModel:       "sonnet",
		reduceModel:    "opus",
		applyModel:     "sonnet",
		efforts:        []string{"low", "medium", "high", "xhigh", "max"},
		promptTokens:   3000,
		loadsRepoNotes: true,
		retention:      claudeCleanupDays,
		repoFiles:      []string{"CLAUDE.md", ".claude/CLAUDE.md"},
		repoRules:      ".claude/rules",
		repoNested:     []string{"CLAUDE.md"},
		repoSettings:   ".claude/settings.json",
	},
	{
		name:   HarnessCodex,
		cli:    "codex",
		source: []string{".codex", "sessions"},
		target: []string{".codex", "AGENTS.md"},
		// Codex loads AGENTS.override.md alone when it isn't blank.
		override: []string{".codex", "AGENTS.override.md"},
		skills:   []string{".codex", "skills"},
		// Codex also loads ~/.agents/skills; its system skills in
		// skills/.system aren't the owner's.
		skillDirs: [][]string{{".codex", "skills"}, {".agents", "skills"}},
		trailer:   "Co-Authored-By: Codex",
		// Codex names its models differently; auto leaves the choice to it.
		mapModel:    "auto",
		reduceModel: "auto",
		applyModel:  "auto",
		// ultra delegates to subagents, and not every model takes it.
		efforts: []string{"low", "medium", "high", "xhigh", "max"},
		// Measured on the runner's own invocation.
		promptTokens:   13000,
		loadsRepoNotes: true,
		// Billed through a ChatGPT plan or an API key, and auto is a model
		// recall can't name, so any rate would be a guess.
		unpriced:   true,
		repoFiles:  []string{"AGENTS.md"},
		repoNested: []string{"AGENTS.md"},
	},
	{
		name:   HarnessKiro,
		cli:    "kiro-cli",
		source: []string{".kiro", "sessions"},
		target: []string{".kiro", "steering", "AGENTS.md"},
		skills: []string{".kiro", "skills"},
		// Kiro writes no trailer of its own, so its owner has it add this one.
		trailer: "Co-Authored-By: Kiro",
		// Kiro names its models differently; auto lets it choose.
		mapModel:    "auto",
		reduceModel: "auto",
		applyModel:  "auto",
		// GPT models also take none.
		efforts: []string{"none", "low", "medium", "high", "xhigh", "max"},
		// recall installs no session-start hook for Kiro, so it loads no
		// repo notes.
		repoFiles:  []string{"AGENTS.md"},
		repoNested: []string{"AGENTS.md"},
	},
	{
		name:   HarnessAgy,
		cli:    "agy",
		source: []string{".gemini", "antigravity-cli", "brain"},
		home:   []string{".gemini"},
		target: []string{".gemini", "GEMINI.md"},
		skills: []string{".gemini", "config", "skills"},
		skillDirs: [][]string{
			{".gemini", "config", "skills"},
			{".agents", "skills"},
			{".gemini", "antigravity-cli", "skills"},
			{".gemini", "skills"},
		},
		trailer:      "Co-Authored-By: Antigravity",
		mapModel:     "auto",
		reduceModel:  "auto",
		applyModel:   "auto",
		efforts:      []string{"none", "low", "medium", "high", "xhigh", "max"},
		promptTokens: 1100,
		unpriced:     true,
		repoFiles:    []string{"AGENTS.md", "GEMINI.md", ".agents/AGENTS.md", ".agents/GEMINI.md"},
		repoNested:   []string{"AGENTS.md", "GEMINI.md"},
	},
}

// defaultHarness is the harness enabled without a table: the first in
// harnesses.
func defaultHarness() string { return harnesses[0].name }

// OverrideLoaded reports whether an override file is loaded in place of
// its target: a regular file that isn't blank, since Codex loads the first
// of the two with text in it.
func OverrideLoaded(path string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(data)) != ""
}

// sourceExists reports whether a transcripts directory is on disk; tests
// swap it.
var sourceExists = func(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// defaultHarnessOn is whether the default harness is enabled when no file
// sets its enabled key: a table declares it, its transcripts directory is
// on disk, or no other harness is enabled.
func defaultHarnessOn(declared, othersOn bool, home string) bool {
	return declared || (home != "" && sourceExists(DefaultSource(defaultHarness(), home))) || !othersOn
}

// KnownHarnesses are the harnesses recall has an adapter for, in the order
// init lists them and PrimaryHarness prefers them.
var KnownHarnesses = func() []string {
	names := make([]string, len(harnesses))
	for i, h := range harnesses {
		names[i] = h.name
	}
	return names
}()

// defaultsFor is the named harness's defaults; ok is false for one recall
// doesn't know.
func defaultsFor(name string) (harnessDefaults, bool) {
	for _, h := range harnesses {
		if h.name == name {
			return h, true
		}
	}
	return harnessDefaults{}, false
}

// Efforts are the effort levels the named runner takes, lowest first; a
// runner recall has no defaults for gets the first known harness's.
func Efforts(runner string) []string {
	h, ok := defaultsFor(runner)
	if !ok {
		h = harnesses[0]
	}
	return h.efforts
}

func under(home string, rel []string) string {
	if len(rel) == 0 {
		return ""
	}
	return filepath.Join(append([]string{home}, rel...)...)
}

// PrimaryHarness is the first known harness that is enabled, else the
// first known one. learn.runner defaults to it, and the loop's skills and
// trailer follow it when learn.runner is unset or names no harness recall
// knows.
func PrimaryHarness(enabled map[string]HarnessSettings) string {
	if names := KnownEnabled(enabled); len(names) > 0 {
		return names[0]
	}
	return KnownHarnesses[0]
}

// KnownEnabled are the known harnesses that are enabled, in table order:
// the agents init offers as the runner.
func KnownEnabled(enabled map[string]HarnessSettings) []string {
	var out []string
	for _, name := range KnownHarnesses {
		if _, ok := enabled[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

// RepoNoteHarnesses are the enabled harnesses whose session-start hook
// loads repo notes, in table order.
func RepoNoteHarnesses(enabled map[string]HarnessSettings) []string {
	var out []string
	for _, h := range harnesses {
		if _, on := enabled[h.name]; on && h.loadsRepoNotes {
			out = append(out, h.name)
		}
	}
	return out
}

// Each Default below is "" for a harness recall doesn't know.

// CLIPromptTokens is about how many tokens a known runner's CLI adds to
// every headless call with its own system prompt; 0 when recall has no
// figure, as for a CLI that bills by the call.
func CLIPromptTokens(name string) int {
	h, _ := defaultsFor(name)
	return h.promptTokens
}

// DefaultModels are the models a known harness's runner asks its CLI for,
// by step.
func DefaultModels(name string) (mapModel, reduceModel, applyModel string) {
	h, _ := defaultsFor(name)
	return h.mapModel, h.reduceModel, h.applyModel
}

// DefaultCLI is the binary a known harness's runner and inventory exec.
func DefaultCLI(name string) string {
	h, _ := defaultsFor(name)
	return h.cli
}

// DefaultSkills is where a known harness loads the owner's own skills from,
// and so where a graduated skill lands.
func DefaultSkills(name, home string) string {
	h, _ := defaultsFor(name)
	return under(home, h.skills)
}

// SkillDirs are the directories a known harness loads the owner's skills
// from, which the skill list reads when its CLI doesn't run.
func SkillDirs(name, home string) []string {
	h, _ := defaultsFor(name)
	if len(h.skillDirs) == 0 {
		if dir := under(home, h.skills); dir != "" {
			return []string{dir}
		}
		return nil
	}
	dirs := make([]string, len(h.skillDirs))
	for i, rel := range h.skillDirs {
		dirs[i] = under(home, rel)
	}
	return dirs
}

// DefaultTrailer is the commit trailer that marks a known harness's commits
// as agent-authored.
func DefaultTrailer(name string) string {
	h, _ := defaultsFor(name)
	return h.trailer
}

// DefaultSource is where a known harness keeps transcripts. A harness recall
// doesn't know must set harness.<name>.source, and harness.<name>.format to
// the known harness whose transcript format it shares.
func DefaultSource(name, home string) string {
	h, _ := defaultsFor(name)
	return under(home, h.source)
}

// IsHarnessHome reports whether dir is a known harness's own home, the
// parent of its default source (or its explicit home), which holds its
// credentials and state.
func IsHarnessHome(dir, home string) bool {
	dir = filepath.Clean(dir)
	for _, h := range harnesses {
		if src := under(home, h.source); src != "" && filepath.Dir(src) == dir {
			return true
		}
		if len(h.home) > 0 && under(home, h.home) == dir {
			return true
		}
	}
	return false
}

// DefaultTarget is the context file a known harness loads in every session
// and the owner edits: CLAUDE.md for Claude Code, the global AGENTS.md
// steering file for Kiro, and ~/.codex/AGENTS.md for Codex, or the
// AGENTS.override.md Codex loads in its place when that isn't blank.
func DefaultTarget(name, home string) string {
	h, _ := defaultsFor(name)
	if o := under(home, h.override); o != "" && OverrideLoaded(o) {
		return o
	}
	return under(home, h.target)
}

// claudeCleanupDays reads cleanupPeriodDays from Claude Code's settings
// file; 30 (Claude Code's default) when unset or unreadable, and 1 when
// below 1, since Claude Code then keeps no session.
func claudeCleanupDays(home string) int {
	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		return 30
	}
	var s struct {
		CleanupPeriodDays *int `json:"cleanupPeriodDays"`
	}
	if json.Unmarshal(data, &s) != nil || s.CleanupPeriodDays == nil {
		return 30
	}
	return max(*s.CleanupPeriodDays, 1)
}

// RetentionDays is how many days a known harness keeps a session before
// deleting it; 0 for one that keeps them, or one recall doesn't know.
func RetentionDays(name, home string) int {
	h, _ := defaultsFor(name)
	if h.retention == nil {
		return 0
	}
	return h.retention(home)
}

// RepoLayout is where the known harnesses look inside a repo, merged over
// the table in order without duplicates: root context files, the rules
// directory, nested context file names, and the settings file.
func RepoLayout() (root []string, rules string, nested []string, settings string) {
	for _, h := range harnesses {
		for _, f := range h.repoFiles {
			if !slices.Contains(root, f) {
				root = append(root, f)
			}
		}
		for _, f := range h.repoNested {
			if !slices.Contains(nested, f) {
				nested = append(nested, f)
			}
		}
		if rules == "" {
			rules = h.repoRules
		}
		if settings == "" {
			settings = h.repoSettings
		}
	}
	return root, rules, nested, settings
}
