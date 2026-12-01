package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/hook"
)

// cli is the Codex CLI binary the inventory runs.
var cli = config.DefaultCLI(config.HarnessCodex)

// inventoryWait bounds one inventory.
const inventoryWait = 30 * time.Second

// skillsListID is the request id of skills/list.
const skillsListID = 2

// Inventory asks Codex's app server, started in dir, for the skills a
// session there gets, then stops it. It makes no model call and writes no
// session. A Codex skill is invoked by name, and Codex reports no built-in
// slash commands, so Commands is every skill; Skills leaves out Codex's
// system skills, which aren't the owner's.
func (c *adapter) Inventory(ctx context.Context, dir string) (harness.Inventory, error) {
	runCtx, cancel := context.WithTimeout(ctx, inventoryWait)
	defer cancel()
	cmd := exec.CommandContext(runCtx, cli, "app-server", "--listen", "stdio://")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), hook.Guard)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return harness.Inventory{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return harness.Inventory{}, err
	}
	if err := cmd.Start(); err != nil {
		return harness.Inventory{}, fmt.Errorf("%s: %w", cli, err)
	}
	for _, msg := range requests(dir) {
		if _, err := stdin.Write(append(msg, '\n')); err != nil {
			break
		}
	}
	inv, perr := parseSkills(stdout)
	cancel()
	_ = stdin.Close()
	_ = cmd.Wait() // killed on purpose once the skills are read
	if perr != nil {
		return harness.Inventory{}, fmt.Errorf("%s app-server: %w", cli, perr)
	}
	return inv, nil
}

// requests are the JSON-RPC lines that ask for the skills in dir.
func requests(dir string) [][]byte {
	msgs := []any{
		map[string]any{"id": 1, "method": "initialize", "params": map[string]any{
			"clientInfo":   map[string]string{"name": "recall", "version": "1"},
			"capabilities": map[string]bool{"experimentalApi": true},
		}},
		map[string]any{"method": "initialized"},
		map[string]any{"id": skillsListID, "method": "skills/list", "params": map[string]any{"cwds": []string{dir}}},
	}
	out := make([][]byte, len(msgs))
	for i, m := range msgs {
		out[i], _ = json.Marshal(m)
	}
	return out
}

// parseSkills reads the app server's lines until the skills/list answer:
// every enabled skill is a command, and each outside the system scope a
// skill.
func parseSkills(r io.Reader) (harness.Inventory, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		var msg struct {
			ID     *int `json:"id"`
			Result struct {
				Data []struct {
					Skills []struct {
						Name    string `json:"name"`
						Enabled bool   `json:"enabled"`
						Scope   string `json:"scope"`
					} `json:"skills"`
				} `json:"data"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil || msg.ID == nil {
			continue
		}
		if msg.Error != nil {
			return harness.Inventory{}, errors.New(msg.Error.Message)
		}
		if *msg.ID != skillsListID {
			continue
		}
		var inv harness.Inventory
		for _, d := range msg.Result.Data {
			for _, s := range d.Skills {
				if !s.Enabled {
					continue
				}
				inv.Commands = append(inv.Commands, s.Name)
				if s.Scope != "system" {
					inv.Skills = append(inv.Skills, s.Name)
				}
			}
		}
		return inv, nil
	}
	if err := sc.Err(); err != nil {
		return harness.Inventory{}, err
	}
	return harness.Inventory{}, errors.New("no skills/list answer")
}
