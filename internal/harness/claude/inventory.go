package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
)

// cli is the Claude Code binary the inventory runs.
var cli = config.DefaultCLI(config.HarnessClaude)

// Inventory starts a headless session in dir and reads the skills and slash
// commands from its init event, the harness's own list, then stops it before
// the model answers. The session isn't saved, so it never shows up as a
// transcript.
func (c *adapter) Inventory(ctx context.Context, dir string) (harness.Inventory, error) {
	var inv harness.Inventory
	timedOut, err := harness.Probe{CLI: cli, Dir: dir, Args: []string{"-p", "reply ok", "--model", "haiku",
		"--output-format", "stream-json", "--verbose", "--max-turns", "1",
		"--no-session-persistence", "--disallowedTools", "*"}}.Run(ctx, func(r io.Reader) (err error) {
		if inv, err = parseInit(r); err != nil {
			return fmt.Errorf("%s -p init: %w", cli, err)
		}
		return nil
	})
	switch {
	case timedOut && err != nil:
		return harness.Inventory{}, fmt.Errorf("%s -p: no init event after %s", cli, harness.ProbeTimeout)
	case err != nil:
		return harness.Inventory{}, err
	}
	return inv, nil
}

// parseInit reads stream-json lines until the system init event.
func parseInit(r io.Reader) (harness.Inventory, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		var ev struct {
			Type             string   `json:"type"`
			Subtype          string   `json:"subtype"`
			Skills           []string `json:"skills"`
			SlashCommands    []string `json:"slash_commands"`
			TerminalCommands []string `json:"terminal_slash_commands"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "system" || ev.Subtype != "init" {
			continue
		}
		return harness.Inventory{Skills: ev.Skills, Commands: append(ev.SlashCommands, ev.TerminalCommands...)}, nil
	}
	if err := sc.Err(); err != nil {
		return harness.Inventory{}, err
	}
	return harness.Inventory{}, errors.New("no init event")
}
