package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/skills"
)

// cli is the Antigravity CLI binary the inventory runs.
var cli = config.DefaultCLI(config.HarnessAgy)

// inventoryWait bounds one inventory probe.
var inventoryWait = 30 * time.Second

// Inventory queries `agy --no-server -p /help` and `-p /skills` in dir without
// starting a model call or writing a session. Built-in skills under
// <root>/builtin/skills stay in Commands and are omitted from Skills.
func (a *adapter) Inventory(ctx context.Context, dir string) (harness.Inventory, error) {
	helpText, err := probeCommand(ctx, dir, "/help")
	if err != nil {
		return harness.Inventory{}, err
	}
	skillsText, err := probeCommand(ctx, dir, "/skills")
	if err != nil {
		return harness.Inventory{}, err
	}
	builtins := map[string]bool{}
	if found, err := skills.Discover([]string{filepath.Join(a.root(), "builtin", "skills")}); err == nil {
		for _, s := range found {
			builtins[s.Name] = true
		}
	}
	var inv harness.Inventory
	seenCmd := map[string]bool{}
	seenSkill := map[string]bool{}
	addCmd := func(name string) {
		if name != "" && !seenCmd[name] {
			seenCmd[name] = true
			inv.Commands = append(inv.Commands, name)
		}
	}
	addSkill := func(name string) {
		if name != "" && !seenSkill[name] {
			seenSkill[name] = true
			inv.Skills = append(inv.Skills, name)
		}
	}
	for _, name := range parseHelpCommands(helpText) {
		addCmd(name)
	}
	for _, name := range parseSkillNames(skillsText) {
		addCmd(name)
		if !builtins[name] {
			addSkill(name)
		}
	}
	return inv, nil
}

func probeCommand(ctx context.Context, dir, command string) (string, error) {
	var body []byte
	timedOut, err := harness.Probe{
		CLI:     cli,
		Dir:     dir,
		Args:    []string{"--no-server", "-p", command, "--output-format", "json"},
		Timeout: inventoryWait,
	}.Run(ctx, func(r io.Reader) error {
		var readErr error
		body, readErr = io.ReadAll(r)
		return readErr
	})
	if timedOut {
		return "", fmt.Errorf("%s %s: timed out after %s", cli, command, inventoryWait)
	}
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", cli, command, err)
	}
	var env struct {
		Status   string `json:"status"`
		Response string `json:"response"`
		Error    string `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", fmt.Errorf("%s %s: unreadable json: %w", cli, command, err)
	}
	if env.Error != "" {
		return "", fmt.Errorf("%s %s: %s", cli, command, env.Error)
	}
	if env.Status != "" && env.Status != "SUCCESS" {
		return "", fmt.Errorf("%s %s: status %s", cli, command, env.Status)
	}
	return env.Response, nil
}

// parseHelpCommands parses `/<name> [(alias1, alias2)]\t<description>` lines.
func parseHelpCommands(text string) []string {
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		col, _, _ := strings.Cut(raw, "\t")
		col = strings.TrimSpace(col)
		if !strings.HasPrefix(col, "/") {
			continue
		}
		col = strings.TrimPrefix(col, "/")
		head, aliases, hasAliases := strings.Cut(col, "(")
		if name := strings.TrimSpace(head); name != "" && !strings.ContainsAny(name, " \t") {
			out = append(out, name)
		}
		if hasAliases {
			inner, _, _ := strings.Cut(aliases, ")")
			for _, part := range strings.Split(inner, ",") {
				a := strings.TrimPrefix(strings.TrimSpace(part), "/")
				if a != "" && !strings.ContainsAny(a, " \t") {
					out = append(out, a)
				}
			}
		}
	}
	return out
}

// parseSkillNames parses `<name>\t<description>` lines from `/skills`.
func parseSkillNames(text string) []string {
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		col, _, hasTab := strings.Cut(raw, "\t")
		name := strings.TrimSpace(col)
		if !hasTab && strings.ContainsAny(name, " \t") {
			continue
		}
		name = strings.TrimPrefix(name, "/")
		if name == "" || strings.ContainsAny(name, " \t") {
			continue
		}
		out = append(out, name)
	}
	return out
}
