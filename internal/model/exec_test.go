package model

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCmdTimeoutKillsGroup(t *testing.T) {
	script := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 60 &\nsleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, _, err := Cmd{Command: script, Timeout: 200 * time.Millisecond}.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no answer after 200ms") {
		t.Errorf("err = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 200*time.Millisecond+WaitDelay {
		t.Errorf("returned after %s", d)
	}
}

func TestCmdKeepsAnswerPastStraggler(t *testing.T) {
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 200 * time.Millisecond
	script := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 8 &\necho answer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, err := Cmd{Command: script}.Run(context.Background())
	if err != nil || strings.TrimSpace(string(out)) != "answer" {
		t.Errorf("out, err = %q, %v; want the answer", out, err)
	}
}

func TestCmdLeavesIgnoredSignal(t *testing.T) {
	signal.Ignore(syscall.SIGHUP)
	defer signal.Reset(syscall.SIGHUP)
	script := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 0.5\necho answer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
	}()
	out, _, err := Cmd{Command: script}.Run(context.Background())
	if err != nil || strings.TrimSpace(string(out)) != "answer" {
		t.Errorf("out, err = %q, %v; want the answer", out, err)
	}
	if !signal.Ignored(syscall.SIGHUP) {
		t.Error("SIGHUP no longer ignored")
	}
}
