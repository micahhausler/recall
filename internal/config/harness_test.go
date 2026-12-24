package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeSources makes every transcripts directory exist, or none, for the
// rest of the test.
func fakeSources(t *testing.T, exist bool) {
	t.Helper()
	old := sourceExists
	sourceExists = func(string) bool { return exist }
	t.Cleanup(func() { sourceExists = old })
}

// Every known harness, on by itself, gives the loop everything it needs
// with no other key set: a new entry in the harness table can't leave a
// default out.
func TestKnownHarnessDefaults(t *testing.T) {
	const home = "/home/you"
	for _, name := range KnownHarnesses {
		var toml strings.Builder
		for _, other := range KnownHarnesses {
			toml.WriteString("[harness." + other + "]\n")
			if other != name {
				toml.WriteString("enabled = false\n")
			}
		}
		b := base(t)
		write(t, b, toml.String())
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings(home, "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		l := s.Learn
		if l.Runner != name || len(l.Targets) != 1 || l.Targets[0] != DefaultTarget(name, home) {
			t.Errorf("%s: runner %q, targets %v", name, l.Runner, l.Targets)
		}
		for what, got := range map[string]string{
			"cli": DefaultCLI(name), "source": s.Harnesses[name].Source, "target": DefaultTarget(name, home),
			"skills": l.Skills, "trailer": l.EvidenceTrailer,
			"map model": l.ObserveModel, "reduce model": l.ProposeModel, "apply model": l.ApplyModel,
		} {
			if got == "" {
				t.Errorf("%s: no default %s", name, what)
			}
		}
	}
}

// A harness recall doesn't know has no defaults, rather than another's.
func TestUnknownHarnessHasNoDefaults(t *testing.T) {
	for what, got := range map[string]string{
		"cli": DefaultCLI("other"), "source": DefaultSource("other", "/home/you"), "target": DefaultTarget("other", "/home/you"),
		"skills": DefaultSkills("other", "/home/you"), "trailer": DefaultTrailer("other"),
	} {
		if got != "" {
			t.Errorf("unknown harness: default %s = %q, want none", what, got)
		}
	}
}

func TestRepoNoteHarnesses(t *testing.T) {
	on := HarnessSettings{Enabled: true}
	for _, tc := range []struct {
		enabled map[string]HarnessSettings
		want    []string
	}{
		{map[string]HarnessSettings{HarnessClaude: on, HarnessKiro: on}, []string{HarnessClaude}},
		{map[string]HarnessSettings{HarnessKiro: on}, nil},
		{map[string]HarnessSettings{HarnessCodex: on, HarnessKiro: on}, []string{HarnessCodex}},
		{map[string]HarnessSettings{HarnessCodex: on, HarnessClaude: on}, []string{HarnessClaude, HarnessCodex}},
		{map[string]HarnessSettings{HarnessAgy: on}, nil},
		{map[string]HarnessSettings{HarnessClaude: on, HarnessAgy: on}, []string{HarnessClaude}},
		{nil, nil},
	} {
		if got := RepoNoteHarnesses(tc.enabled); !slices.Equal(got, tc.want) {
			t.Errorf("RepoNoteHarnesses(%v) = %v, want %v", tc.enabled, got, tc.want)
		}
	}
}

// KnownEnabled lists the known harnesses that are enabled, in table order,
// and leaves out one recall doesn't know.
func TestKnownEnabled(t *testing.T) {
	for _, tc := range []struct {
		enabled []string
		want    string
	}{
		{nil, ""},
		{[]string{"claude"}, "claude"},
		{[]string{"kiro"}, "kiro"},
		{[]string{"kiro", "claude"}, "claude,kiro"},
		{[]string{"claude-work", "kiro", "claude"}, "claude,kiro"},
	} {
		enabled := map[string]HarnessSettings{}
		for _, name := range tc.enabled {
			enabled[name] = HarnessSettings{Enabled: true}
		}
		if got := strings.Join(KnownEnabled(enabled), ","); got != tc.want {
			t.Errorf("KnownEnabled(%v) = %q, want %q", tc.enabled, got, tc.want)
		}
	}
}

// The default harness is enabled without a table only when its transcripts
// directory exists or no other harness is enabled; an enabled key always
// wins.
func TestDefaultHarnessRule(t *testing.T) {
	const home = "/home/you"
	def, other := KnownHarnesses[0], KnownHarnesses[1]
	for _, tc := range []struct {
		name, toml  string
		hasSessions bool
		enabled     []string
	}{
		{"default only", "", true, []string{def}},
		{"nothing yet", "", false, []string{def}},
		{"other only", "[harness." + other + "]\n", false, []string{other}},
		{"both", "[harness." + other + "]\n", true, []string{def, other}},
		{"other enabled, default enabled with no directory", "[harness." + def + "]\nenabled = true\n[harness." + other + "]\n", false, []string{def, other}},
		{"other enabled, default disabled with its directory", "[harness." + def + "]\nenabled = false\n[harness." + other + "]\n", true, []string{other}},
		{"other enabled, default table sets only source", "[harness." + def + "]\nsource = \"/elsewhere\"\n[harness." + other + "]\n", false, []string{def, other}},
		{"other disabled", "[harness." + other + "]\nenabled = false\n", false, []string{def}},
		{"events harness only", "[harness.chat]\nformat = \"events\"\n", false, []string{"chat"}},
	} {
		fakeSources(t, tc.hasSessions)
		s, err := loadText(t, tc.toml).Settings(home, "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		var enabled []string
		for name := range s.Harnesses {
			enabled = append(enabled, name)
		}
		slices.Sort(enabled)
		want := slices.Sorted(slices.Values(tc.enabled))
		if !slices.Equal(enabled, want) {
			t.Errorf("%s: enabled = %v, want %v", tc.name, enabled, want)
		}
	}

	// With only the other harness enabled, the loop follows it.
	fakeSources(t, false)
	s, err := loadText(t, "[harness."+other+"]\n").Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	l := s.Learn
	if p := PrimaryHarness(s.Harnesses); p != other || l.Runner != other ||
		!slices.Equal(l.Targets, []string{DefaultTarget(other, home)}) || l.Skills != DefaultSkills(other, home) {
		t.Errorf("other only: primary %q, runner %q, targets %v, skills %q", p, l.Runner, l.Targets, l.Skills)
	}
}

// Sessions that appear later enable the default harness beside the other one, and
// a runner init pinned stays where it was, with its skills.
func TestDefaultHarnessSessionsLater(t *testing.T) {
	const home = "/home/you"
	def, other := KnownHarnesses[0], KnownHarnesses[1]
	c := loadText(t, "[harness."+other+"]\nenabled = true\n[learn]\nrunner = \""+other+"\"\n")
	fakeSources(t, true)
	s, err := c.Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	_, defOn := s.Harnesses[def]
	_, otherOn := s.Harnesses[other]
	if !defOn || !otherOn || s.Learn.Runner != other || s.Learn.Skills != DefaultSkills(other, home) {
		t.Errorf("enabled %v %v, runner %q, skills %q", defOn, otherOn, s.Learn.Runner, s.Learn.Skills)
	}
}

// The rule asks for the default harness's own transcripts directory.
func TestDefaultHarnessSource(t *testing.T) {
	var asked []string
	old := sourceExists
	sourceExists = func(p string) bool { asked = append(asked, p); return false }
	t.Cleanup(func() { sourceExists = old })
	if !defaultHarnessOn(false, false, "/home/you") || defaultHarnessOn(false, true, "/home/you") || !defaultHarnessOn(true, true, "/home/you") {
		t.Error("rule")
	}
	if defaultHarnessOn(false, true, "") {
		t.Error("an empty home stats a relative path")
	}
	if want := DefaultSource(KnownHarnesses[0], "/home/you"); !slices.Contains(asked, want) {
		t.Errorf("asked %v, want %s", asked, want)
	}
}

func TestIsHarnessHome(t *testing.T) {
	const home = "/home/you"
	for dir, want := range map[string]bool{
		"/home/you/.claude": true, "/home/you/.claude/": true, "/home/you/.kiro": true,
		"/home/you/.gemini": true, "/home/you/.gemini/antigravity-cli": true,
		"/home/you/.gemini/config": false, "/home/you/.kiro/steering": false,
		"/home/you": false, "/home/you/src/app": false,
	} {
		if got := IsHarnessHome(dir, home); got != want {
			t.Errorf("IsHarnessHome(%q) = %v, want %v", dir, got, want)
		}
	}
}

// Codex's defaults: auto models, efforts without ultra, and AGENTS.md.
func TestCodexDefaults(t *testing.T) {
	const home = "/home/you"
	if got := Efforts(HarnessCodex); !slices.Equal(got, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("efforts = %v", got)
	}
	m, r, a := DefaultModels(HarnessCodex)
	if m != "auto" || r != "auto" || a != "auto" {
		t.Errorf("models = %q, %q, %q", m, r, a)
	}
	for what, got := range map[string]string{
		"cli": DefaultCLI(HarnessCodex), "source": DefaultSource(HarnessCodex, home), "target": DefaultTarget(HarnessCodex, home),
		"skills": DefaultSkills(HarnessCodex, home), "trailer": DefaultTrailer(HarnessCodex),
	} {
		want := map[string]string{"cli": "codex", "source": home + "/.codex/sessions", "target": home + "/.codex/AGENTS.md",
			"skills": home + "/.codex/skills", "trailer": "Co-Authored-By: Codex"}[what]
		if got != want {
			t.Errorf("%s = %q, want %q", what, got, want)
		}
	}
	if CLIPromptTokens(HarnessCodex) != 13000 {
		t.Errorf("prompt tokens = %d", CLIPromptTokens(HarnessCodex))
	}
}

// Antigravity's defaults: auto models, six effort levels, GEMINI.md, and
// personal skills under ~/.gemini/config/skills.
func TestAgyDefaults(t *testing.T) {
	const home = "/home/you"
	if got := Efforts(HarnessAgy); !slices.Equal(got, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("efforts = %v", got)
	}
	m, r, a := DefaultModels(HarnessAgy)
	if m != "auto" || r != "auto" || a != "auto" {
		t.Errorf("models = %q, %q, %q", m, r, a)
	}
	for what, got := range map[string]string{
		"cli": DefaultCLI(HarnessAgy), "source": DefaultSource(HarnessAgy, home), "target": DefaultTarget(HarnessAgy, home),
		"skills": DefaultSkills(HarnessAgy, home), "trailer": DefaultTrailer(HarnessAgy),
	} {
		want := map[string]string{"cli": "agy", "source": home + "/.gemini/antigravity-cli/brain", "target": home + "/.gemini/GEMINI.md",
			"skills": home + "/.gemini/config/skills", "trailer": "Co-Authored-By: Antigravity"}[what]
		if got != want {
			t.Errorf("%s = %q, want %q", what, got, want)
		}
	}
	if CLIPromptTokens(HarnessAgy) != 1100 {
		t.Errorf("prompt tokens = %d", CLIPromptTokens(HarnessAgy))
	}
}

// A machine with only Antigravity sessions: init enables agy and pins it as
// the runner, and claude stays disabled.
func TestAgyOnlyMachine(t *testing.T) {
	const home = "/home/you"
	old := sourceExists
	sourceExists = func(p string) bool { return p == DefaultSource(HarnessAgy, home) }
	t.Cleanup(func() { sourceExists = old })
	a := DefaultAnswers()
	a.Detected, a.Home = []string{HarnessAgy}, home
	c := loadText(t, "")
	plan, _ := Fresh(c, a, "")
	if got := planKeys(plan); !strings.HasPrefix(got, `harness.agy.enabled=true learn.runner="agy" `) {
		t.Errorf("plan = %s", got)
	}
	s, err := c.With(plan).Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	_, claude := s.Harnesses[HarnessClaude]
	l := s.Learn
	if claude || PrimaryHarness(s.Harnesses) != HarnessAgy || l.Runner != HarnessAgy ||
		!slices.Equal(l.Targets, []string{home + "/.gemini/GEMINI.md"}) || l.Skills != home+"/.gemini/config/skills" ||
		l.EvidenceTrailer != "Co-Authored-By: Antigravity" || l.ObserveModel != "auto" {
		t.Errorf("claude enabled %v, learn %+v", claude, l)
	}
}

// A machine with only Codex sessions: init enables codex and pins it as
// the runner, and claude stays disabled.
func TestCodexOnlyMachine(t *testing.T) {
	const home = "/home/you"
	old := sourceExists
	sourceExists = func(p string) bool { return p == DefaultSource(HarnessCodex, home) }
	t.Cleanup(func() { sourceExists = old })
	a := DefaultAnswers()
	a.Detected, a.Home = []string{HarnessCodex}, home
	c := loadText(t, "")
	plan, _ := Fresh(c, a, "")
	if got := planKeys(plan); !strings.HasPrefix(got, `harness.codex.enabled=true learn.runner="codex" `) {
		t.Errorf("plan = %s", got)
	}
	s, err := c.With(plan).Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	_, claude := s.Harnesses[HarnessClaude]
	l := s.Learn
	if claude || PrimaryHarness(s.Harnesses) != HarnessCodex || l.Runner != HarnessCodex ||
		!slices.Equal(l.Targets, []string{home + "/.codex/AGENTS.md"}) || l.Skills != home+"/.codex/skills" ||
		l.EvidenceTrailer != "Co-Authored-By: Codex" || l.ObserveModel != "auto" {
		t.Errorf("claude enabled %v, learn %+v", claude, l)
	}
}

// When Codex's override file has text, Codex loads only it, so it is the
// target; a blank one Codex skips.
func TestCodexOverrideTarget(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	if got := DefaultTarget(HarnessCodex, home); got != filepath.Join(dir, "AGENTS.md") {
		t.Errorf("no override: %s", got)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(dir, "AGENTS.override.md")
	for _, blank := range []string{"", " \n\t\n"} {
		if err := os.WriteFile(override, []byte(blank), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := DefaultTarget(HarnessCodex, home); got != filepath.Join(dir, "AGENTS.md") {
			t.Errorf("blank override %q: %s", blank, got)
		}
	}
	if err := os.WriteFile(override, []byte("# Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultTarget(HarnessCodex, home); got != override {
		t.Errorf("override: %s", got)
	}
	s, err := loadText(t, "[harness.codex]\n").Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Learn.Targets, override) || slices.Contains(s.Learn.Targets, filepath.Join(dir, "AGENTS.md")) {
		t.Errorf("targets = %v", s.Learn.Targets)
	}
}

// The skill list reads every directory a harness loads the owner's skills
// from, which for Codex includes the shared ~/.agents/skills and not its
// system skills.
func TestSkillDirs(t *testing.T) {
	const home = "/home/you"
	for _, tc := range []struct {
		name string
		want []string
	}{
		{HarnessClaude, []string{home + "/.claude/skills"}},
		{HarnessKiro, []string{home + "/.kiro/skills"}},
		{HarnessCodex, []string{home + "/.codex/skills", home + "/.agents/skills"}},
		{HarnessAgy, []string{home + "/.gemini/config/skills", home + "/.agents/skills", home + "/.gemini/antigravity-cli/skills", home + "/.gemini/skills"}},
		{"other", nil},
	} {
		if got := SkillDirs(tc.name, home); !slices.Equal(got, tc.want) {
			t.Errorf("SkillDirs(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	if DefaultSkills(HarnessCodex, home) != home+"/.codex/skills" {
		t.Errorf("graduated skills land in %s", DefaultSkills(HarnessCodex, home))
	}
}

// Only Claude Code deletes old sessions, after cleanupPeriodDays or its
// 30-day default.
func TestRetentionDays(t *testing.T) {
	home := t.TempDir()
	want := map[string]int{HarnessClaude: 30, HarnessCodex: 0, HarnessKiro: 0, HarnessAgy: 0, "other": 0}
	for name, days := range want {
		if got := RetentionDays(name, home); got != days {
			t.Errorf("%s: %d, want %d", name, got, days)
		}
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	for body, days := range map[string]int{`{"cleanupPeriodDays": 400}`: 400, `{"cleanupPeriodDays": 0}`: 1, `{"cleanupPeriodDays": -5}`: 1, `not json`: 30, `{}`: 30} {
		if err := os.WriteFile(settings, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := RetentionDays(HarnessClaude, home); got != days {
			t.Errorf("%s: %d, want %d", body, got, days)
		}
	}
}

// A repo's files are every known harness's, once each.
func TestRepoLayout(t *testing.T) {
	root, rules, nested, settings := RepoLayout()
	if !slices.Equal(root, []string{"CLAUDE.md", ".claude/CLAUDE.md", "AGENTS.md", "GEMINI.md", ".agents/AGENTS.md", ".agents/GEMINI.md"}) ||
		rules != ".claude/rules" || !slices.Equal(nested, []string{"CLAUDE.md", "AGENTS.md", "GEMINI.md"}) ||
		settings != ".claude/settings.json" {
		t.Errorf("layout = %v %q %v %q", root, rules, nested, settings)
	}
}
