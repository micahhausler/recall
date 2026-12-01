package codex

import (
	"bufio"
	"cmp"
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
var inventoryWait = 30 * time.Second

// Request ids.
const (
	initializeID = 1
	skillsListID = 2
)

// methods names each request id, for an error answer.
var methods = map[int]string{initializeID: "initialize", skillsListID: "skills/list"}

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
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()
	_ = stdin.Close()
	_ = cmd.Wait() // killed on purpose once the skills are read
	var na noAnswer
	if timedOut && errors.As(perr, &na) {
		return harness.Inventory{}, fmt.Errorf("%s app-server: timed out after %s waiting for %s", cli, inventoryWait, na.method)
	}
	if perr != nil {
		return harness.Inventory{}, fmt.Errorf("%s app-server: %w", cli, perr)
	}
	return inv, nil
}

// requests are the JSON-RPC lines that ask for the skills in dir.
func requests(dir string) [][]byte {
	msgs := []any{
		map[string]any{"id": initializeID, "method": methods[initializeID], "params": map[string]any{
			"clientInfo":   map[string]string{"name": "recall", "version": "1"},
			"capabilities": map[string]bool{"experimentalApi": true},
		}},
		map[string]any{"method": "initialized"},
		map[string]any{"id": skillsListID, "method": methods[skillsListID], "params": map[string]any{"cwds": []string{dir}}},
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
	waiting := initializeID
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
			return harness.Inventory{}, fmt.Errorf("%s: %s", cmp.Or(methods[*msg.ID], fmt.Sprintf("request %d", *msg.ID)), msg.Error.Message)
		}
		if *msg.ID == initializeID {
			waiting = skillsListID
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
	return harness.Inventory{}, noAnswer{methods[waiting]}
}

// noAnswer is a stream that ended before the answer to method.
type noAnswer struct{ method string }

func (e noAnswer) Error() string { return "no " + e.method + " answer" }
