// Package kiropower installs the recall power into Kiro.
package kiropower

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/micahhausler/recall/internal/hook"
)

// PowerSkills lists the skills a power ships, the directories under its
// skills/.
func PowerSkills(power fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(power, "skills")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// InstallPower replaces the power plugin.json names: it runs `<bin>
// powers uninstall <name>`, where a power that isn't installed is fine,
// then `<bin> powers install` on a copy of power in a fresh temp dir,
// which it removes afterward. It returns the install's last output line.
// The CLI installs only from a directory: no URL, file, or stdin.
func InstallPower(ctx context.Context, bin string, power fs.FS) (string, error) {
	name, err := powerName(power)
	if err != nil {
		return "", err
	}
	if _, err := runPowers(ctx, bin, "", "uninstall", name); err != nil && !notInstalled(err) {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "recall-power-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	// The power's own directory is named like it, in case the CLI names
	// the install after the directory rather than plugin.json.
	dir := filepath.Join(tmp, name)
	if err := os.CopyFS(dir, power); err != nil {
		return "", err
	}
	msg, err := runPowers(ctx, bin, tmp, "install", dir)
	if err != nil {
		return "", err
	}
	return msg[strings.LastIndex(msg, "\n")+1:], nil
}

// powerName is the name in the power's plugin.json.
func powerName(power fs.FS) (string, error) {
	data, err := fs.ReadFile(power, "plugin.json")
	if err != nil {
		return "", err
	}
	var m struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return "", fmt.Errorf("plugin.json: %w", err)
	}
	if m.Name == "" {
		return "", fmt.Errorf("plugin.json: no name")
	}
	return m.Name, nil
}

// powersError is a failed `powers` call and what it printed.
type powersError struct {
	msg string
	err error
}

func (e *powersError) Error() string { return e.msg }
func (e *powersError) Unwrap() error { return e.err }

// notInstalled reports whether err is uninstall saying there was no such
// power.
func notInstalled(err error) bool {
	var pe *powersError
	if !errors.As(err, &pe) {
		return false
	}
	out := strings.ToLower(pe.msg)
	for _, s := range []string{"not installed", "not found", "does not exist", "doesn't exist", "no such", "not exist"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

// runPowers runs `<bin> powers <args>` in dir and returns its trimmed
// output, stdout first.
func runPowers(ctx context.Context, bin, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, append([]string{"powers"}, args...)...)
	cmd.Dir = dir
	// The same guard model calls carry (hook.Guard).
	cmd.Env = append(os.Environ(), hook.Guard)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		what := bin + " powers " + args[0]
		if msg := strings.TrimSpace(errOut.String() + "\n" + out.String()); msg != "" {
			return "", &powersError{msg: fmt.Sprintf("%s: %v: %s", what, err, msg), err: err}
		}
		return "", &powersError{msg: fmt.Sprintf("%s: %v", what, err), err: err}
	}
	msg := strings.TrimSpace(out.String())
	if msg == "" {
		msg = strings.TrimSpace(errOut.String())
	}
	return msg, nil
}
