package kiro

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/model"
)

// cli is the Kiro CLI binary the inventory runs.
var cli = config.DefaultCLI(config.HarnessKiro)

// Inventory starts a headless Kiro session in dir and reads the skills and
// slash commands it advertises, the harness's own list, then stops it once
// the turn starts and deletes the session, so it never shows up as a
// transcript.
func (k *adapter) Inventory(ctx context.Context, dir string) (harness.Inventory, error) {
	var inv harness.Inventory
	var session string
	timedOut, err := harness.Probe{CLI: cli, Dir: dir, Args: []string{"chat", "--no-interactive",
		"--output-format", "stream-json", "--trust-tools=", "reply ok"}}.Run(ctx, func(r io.Reader) (err error) {
		if inv, session, err = parseCommands(r); err != nil {
			return fmt.Errorf("%s chat: %w", cli, err)
		}
		return nil
	})
	if session != "" {
		deleteSession(ctx, cli, session)
	}
	switch {
	case timedOut && err != nil:
		return harness.Inventory{}, fmt.Errorf("%s chat: no commands after %s", cli, harness.ProbeTimeout)
	case err != nil:
		return harness.Inventory{}, err
	}
	return inv, nil
}

// deleteSession removes a session, bounded even when ctx has ended.
func deleteSession(ctx context.Context, cli, session string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "chat", "--delete-session", session)
	cmd.WaitDelay = model.WaitDelay
	_ = cmd.Run()
}

// deleteWait bounds one session delete.
const deleteWait = 15 * time.Second

// streamLine is one stream-json line: an ACP session update, or the
// run's start, finish, or error.
type streamLine struct {
	Type string `json:"type"`
	Data struct {
		SessionID string `json:"sessionId"`
		Message   string `json:"message"`
		Update    struct {
			SessionUpdate     string `json:"sessionUpdate"`
			AvailableCommands []struct {
				Name string `json:"name"`
				Meta struct {
					Kiro struct {
						Type string `json:"type"`
					} `json:"kiro"`
				} `json:"_meta"`
			} `json:"availableCommands"`
			Meta struct {
				Kiro struct {
					Kind string `json:"kind"`
				} `json:"kiro"`
			} `json:"_meta"`
		} `json:"update"`
	} `json:"data"`
}

// parseCommands reads stream-json until the turn starts, keeping the
// last command list Kiro advertised before it (MCP prompts arrive in later
// updates than skills and agents). It returns the session id too, so the
// caller can delete the session.
func parseCommands(r io.Reader) (harness.Inventory, string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	var inv harness.Inventory
	var session string
	seen := false
	for sc.Scan() {
		var l streamLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if l.Data.SessionID != "" {
			session = l.Data.SessionID
		}
		switch {
		case l.Type == "runError":
			return harness.Inventory{}, session, errors.New(l.Data.Message)
		case l.Type == "runFinished", l.Data.Update.Meta.Kiro.Kind == "turn_start":
			if !seen {
				return harness.Inventory{}, session, errors.New("no available commands")
			}
			return inv, session, nil
		case l.Data.Update.SessionUpdate == "available_commands_update":
			seen = true
			inv = harness.Inventory{}
			for _, c := range l.Data.Update.AvailableCommands {
				if c.Meta.Kiro.Type == "skill" {
					inv.Skills = append(inv.Skills, c.Name)
				}
				inv.Commands = append(inv.Commands, c.Name)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return harness.Inventory{}, session, err
	}
	if !seen {
		return harness.Inventory{}, session, errors.New("no available commands")
	}
	return inv, session, nil
}
