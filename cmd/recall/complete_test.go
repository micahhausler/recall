package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/micahhausler/recall/internal/config"
)

const completeTOML = `host = "laptop-a"
[learn]
runner = "kiro"
[harness.work]
format = "claude"
source = "/home/you/work"
[recur.jobs.nightly]
schedule = "0 3 * * *"
command = "recall sync"
[extensions]
keep = ["/home/you/keep.md"]
`

func loadComplete(t *testing.T, toml string) *config.Config {
	t.Helper()
	home := tempHome(t, toml)
	c, err := config.Load(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every completion script is non-empty and completes recall.
func TestCompletionScripts(t *testing.T) {
	for _, shell := range []string{"zsh", "bash", "fish"} {
		code, out, errText := capture(t, "completion", shell)
		if code != 0 || errText != "" || !strings.Contains(out, "recall") || !strings.Contains(out, "__complete") {
			t.Errorf("completion %s = %d, %d bytes, %q", shell, code, len(out), errText)
		}
	}
	for _, args := range [][]string{{"completion"}, {"completion", "powershell"}, {"completion", "zsh", "bash"}} {
		if code, out, errText := capture(t, args...); code != 2 || out != "" || !strings.Contains(errText, "recall completion zsh|bash|fish") {
			t.Errorf("recall %v = %d, %q, %q", args, code, out, errText)
		}
	}
}

// Keys fill each * from the config's tables, the known harnesses, and the
// timer's job.
func TestCompleteKeys(t *testing.T) {
	keys := completeKeys(loadComplete(t, completeTOML))
	for _, want := range []string{
		"host", "learn.runner", "store.kind",
		"harness.claude.enabled", "harness.kiro.source", "harness.work.format",
		"recur.jobs." + config.SyncJob + ".schedule", "recur.jobs.nightly.command",
		"extensions.keep",
	} {
		if !slices.Contains(keys, want) {
			t.Errorf("keys lack %s", want)
		}
	}
	if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
		t.Error("keys aren't sorted and unique")
	}
	for _, k := range keys {
		if strings.Contains(k, "*") {
			t.Errorf("key %s keeps its wildcard", k)
		}
	}
}

func TestCompleteValues(t *testing.T) {
	c := loadComplete(t, completeTOML)
	for _, tc := range []struct {
		key  string
		want []string
		dir  cobra.ShellCompDirective
	}{
		{"store.kind", []string{"fs", "s3"}, cobra.ShellCompDirectiveNoFileComp},
		{"harness.work.format", config.Formats, cobra.ShellCompDirectiveNoFileComp},
		{"learn.runner", config.KnownHarnesses, cobra.ShellCompDirectiveNoFileComp},
		{"learn.observe_effort", config.Efforts("kiro"), cobra.ShellCompDirectiveNoFileComp},
		{"learn.apply_effort", config.Efforts("kiro"), cobra.ShellCompDirectiveNoFileComp},
		{"learn.review", []string{"branch", "pr"}, cobra.ShellCompDirectiveNoFileComp},
		{"learn.evidence", []string{"github"}, cobra.ShellCompDirectiveNoFileComp},
		{"learn.replay", []string{"true", "false"}, cobra.ShellCompDirectiveNoFileComp},
		{"harness.work.enabled", []string{"true", "false"}, cobra.ShellCompDirectiveNoFileComp},
		{"store.path", nil, cobra.ShellCompDirectiveDefault},
		{"learn.repos", nil, cobra.ShellCompDirectiveDefault},
		{"host", nil, cobra.ShellCompDirectiveNoFileComp},
		{"no.such.key", nil, cobra.ShellCompDirectiveNoFileComp},
	} {
		got, dir := completeValues(c, "", tc.key)
		for _, w := range tc.want {
			if !slices.Contains(got, w) {
				t.Errorf("%s values = %v, lack %s", tc.key, got, w)
			}
		}
		if tc.want == nil && got != nil {
			t.Errorf("%s values = %v, want none", tc.key, got)
		}
		if dir != tc.dir {
			t.Errorf("%s directive = %v, want %v", tc.key, dir, tc.dir)
		}
	}
	if got, _ := completeValues(loadComplete(t, "host = \"laptop-a\"\n"), "", "learn.propose_effort"); !slices.Equal(got, config.Efforts(config.KnownHarnesses[0])) {
		t.Errorf("default runner's efforts = %v", got)
	}
}

// Bool keys complete true and false, and path keys as files, exactly as
// the schema's kinds say.
func TestCompleteValuesFollowKinds(t *testing.T) {
	c := loadComplete(t, completeTOML)
	var bools, paths []string
	for _, p := range config.Patterns() {
		got, dir := completeValues(c, "", strings.ReplaceAll(p, "*", "x"))
		if slices.Equal(got, []string{"true", "false"}) {
			bools = append(bools, p)
		}
		if dir == cobra.ShellCompDirectiveDefault {
			paths = append(paths, p)
		}
	}
	wantBools := []string{"archive-chats.redact", "harness.*.enabled", "recur.jobs.*.enabled", "learn.replay"}
	wantPaths := []string{"store.path", "harness.*.source", "learn.targets", "learn.repos", "learn.repo_notes",
		"learn.skills", "learn.bin", "learn.settings", "lint.ignore", "keep.targets", "keep.bin", "keep.public",
		"review.repos.*.path", "review.repos.*.git_dir", "extensions.*"}
	if !slices.Equal(bools, wantBools) {
		t.Errorf("bool keys = %v, want %v", bools, wantBools)
	}
	if !slices.Equal(paths, wantPaths) {
		t.Errorf("path keys = %v, want %v", paths, wantPaths)
	}
}

// Each key the value table names is a schema pattern.
func TestValuePatternsInSchema(t *testing.T) {
	schema := config.Patterns()
	for _, p := range valuePatterns() {
		if !slices.Contains(schema, p) {
			t.Errorf("value completion names %s, which the schema lacks", p)
		}
	}
}

func TestCompleteJobs(t *testing.T) {
	if got := completeJobs(loadComplete(t, completeTOML)); !slices.Equal(got, []string{"nightly"}) {
		t.Errorf("jobs = %v", got)
	}
}

// The shell's __complete call reaches the same candidates, filtered by
// what's typed, and warns about nothing.
func TestDunderComplete(t *testing.T) {
	tempHome(t, completeTOML+"[learn.old]\n")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "get", "learn.ru"}, "learn.runner\n:4\n"},
		{[]string{"config", "set", "learn.ru"}, "learn.runner\n:4\n"},
		{[]string{"config", "set", "learn.runner", ""}, strings.Join(config.KnownHarnesses, "\n") + "\n:4\n"},
		{[]string{"config", "set", "learn.runner", "k"}, "kiro\n:4\n"},
		{[]string{"config", "set", "learn.runner", "a"}, "agy\n:4\n"},
		{[]string{"config", "set", "learn.runner", "c"}, "claude\ncodex\n:4\n"},
		{[]string{"config", "set", "store.path", ""}, ":0\n"},
		{[]string{"config", "set", "host", "x", ""}, ":4\n"},
		{[]string{"config", "get", "host", ""}, ":4\n"},
		{[]string{"recur", "run", ""}, "nightly\n:4\n"},
		{[]string{"recur", "run", "nightly", ""}, ":4\n"},
	} {
		code, out, errText := capture(t, append([]string{"__complete"}, tc.args...)...)
		if code != 0 || out != tc.want || strings.Contains(errText, "recall:") {
			t.Errorf("__complete %q = %d, %q, %q; want %q", tc.args, code, out, errText, tc.want)
		}
	}
	tempHome(t, "not toml [")
	if code, out, _ := capture(t, "__complete", "config", "get", ""); code != 0 || out != ":4\n" {
		t.Errorf("__complete on a broken config = %d, %q", code, out)
	}
}
