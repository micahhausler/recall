package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/micahhausler/recall/internal/hook"
	"github.com/micahhausler/recall/internal/model"
)

// ProbeTimeout bounds a Probe that sets no Timeout.
const ProbeTimeout = 60 * time.Second

// Probe starts a harness CLI with the hook guard, hands its stdout to read,
// and stops it when read returns or the timeout passes.
type Probe struct {
	CLI     string
	Args    []string
	Dir     string
	Stdin   [][]byte      // lines written before reading; nil leaves stdin empty
	Timeout time.Duration // zero is ProbeTimeout
}

// Run reports whether the timeout stopped the CLI, and read's error.
func (p Probe) Run(ctx context.Context, read func(io.Reader) error) (timedOut bool, err error) {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = ProbeTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, p.CLI, p.Args...)
	cmd.Dir = p.Dir
	cmd.Env = append(os.Environ(), hook.Guard)
	var stdin io.WriteCloser
	if p.Stdin != nil {
		if stdin, err = cmd.StdinPipe(); err != nil {
			return false, err
		}
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return false, err
	}
	defer pr.Close()
	cmd.Stdout = pw
	g := model.Contain(cmd)
	err = g.Start()
	pw.Close()
	if err != nil {
		return false, fmt.Errorf("%s: %w", p.CLI, err)
	}
	// A child that left the group may hold stdout open; the read ends anyway.
	readDone := make(chan struct{})
	stopRead := context.AfterFunc(runCtx, func() {
		select {
		case <-time.After(model.WaitDelay):
			pr.Close()
		case <-readDone:
		}
	})
	for _, line := range p.Stdin {
		if _, err := stdin.Write(append(line, '\n')); err != nil {
			break
		}
	}
	err = read(pr)
	close(readDone)
	stopRead()
	timedOut = errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()
	if stdin != nil {
		_ = stdin.Close()
	}
	_ = g.Wait() // killed on purpose once read returns
	return timedOut, err
}
