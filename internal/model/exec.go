package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/micahhausler/recall/internal/hook"
)

// ScratchDir is an empty directory for a run that needs no files, and the
// func that removes it.
func ScratchDir() (string, func(), error) {
	dir, err := os.MkdirTemp("", "recall-run-")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { os.RemoveAll(dir) }, nil
}

// DefaultTimeout bounds a model call whose Cmd sets none.
const DefaultTimeout = 30 * time.Minute

// WaitDelay is how long a stopped CLI's pipes may stay open.
const WaitDelay = 5 * time.Second

// Cmd is one headless harness run.
type Cmd struct {
	Command string
	Args    []string
	Dir     string
	// Unset are environment variables the run drops.
	Unset []string
	Input string
	// Timeout is zero for DefaultTimeout.
	Timeout time.Duration
}

// Run runs c with Input on stdin and hook.Guard set, and returns its
// stdout, its trimmed stderr, and its exit error.
func (c Cmd) Run(ctx context.Context) ([]byte, string, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, c.Command, c.Args...)
	cmd.Dir = c.Dir
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(c.Unset, name)
	})
	cmd.Env = append(env, hook.Guard)
	cmd.Stdin = strings.NewReader(c.Input)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := Contain(cmd).Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		err = fmt.Errorf("no answer after %s", timeout)
	}
	return out.Bytes(), strings.TrimSpace(errOut.String()), err
}

// stopSignals end recall; a contained CLI is killed first.
var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// waitDelay is WaitDelay; tests shorten it.
var waitDelay = WaitDelay

// Group runs a CLI in its own process group: its context's end or a stop
// signal kills the group, and the signal then reaches recall as before.
// A signal recall ignores stays ignored.
type Group struct {
	cmd      *exec.Cmd
	sigs     chan os.Signal
	done     chan struct{}
	finished chan struct{}
}

// Contain readies cmd, not yet started, to run as a Group.
func Contain(cmd *exec.Cmd) *Group {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	cmd.WaitDelay = waitDelay
	return &Group{cmd: cmd}
}

// killGroup kills pid's process group; a group already gone is
// os.ErrProcessDone.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	// darwin: a group of zombies only.
	if errors.Is(err, syscall.ESRCH) || (runtime.GOOS == "darwin" && errors.Is(err, syscall.EPERM)) {
		return os.ErrProcessDone
	}
	return err
}

// raise kills the group, if any, and hands sig to recall's own handling.
func raise(sigs chan os.Signal, pid int, sig os.Signal) {
	if pid > 0 {
		_ = killGroup(pid)
	}
	signal.Stop(sigs)
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(sig)
	}
}

// Start starts the CLI and forwards stop signals to its group.
func (g *Group) Start() error {
	var watch []os.Signal
	for _, sig := range stopSignals {
		if !signal.Ignored(sig) {
			watch = append(watch, sig)
		}
	}
	if len(watch) > 0 {
		g.sigs = make(chan os.Signal, 1)
		signal.Notify(g.sigs, watch...)
	}
	if err := g.cmd.Start(); err != nil {
		if g.sigs != nil {
			signal.Stop(g.sigs)
			select {
			case sig := <-g.sigs:
				raise(g.sigs, 0, sig)
			default:
			}
		}
		return err
	}
	if g.sigs == nil {
		return nil
	}
	pid := g.cmd.Process.Pid
	g.done, g.finished = make(chan struct{}), make(chan struct{})
	go func(sigs chan os.Signal, done, finished chan struct{}) {
		defer close(finished)
		select {
		case sig := <-sigs:
			raise(sigs, pid, sig)
		case <-done:
			select {
			case sig := <-sigs:
				raise(sigs, pid, sig)
			default:
			}
		}
	}(g.sigs, g.done, g.finished)
	return nil
}

// Wait waits for the CLI, then kills whatever it left in its group. A CLI
// that exited cleanly keeps its answer even when a child held its output.
func (g *Group) Wait() error {
	err := g.cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if g.sigs != nil {
		signal.Stop(g.sigs)
		close(g.done)
		<-g.finished
	}
	_ = killGroup(g.cmd.Process.Pid)
	return err
}

// Run starts the CLI and waits for it.
func (g *Group) Run() error {
	if err := g.Start(); err != nil {
		return err
	}
	return g.Wait()
}
