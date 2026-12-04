package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

// selfPath is the path scheduler lines name: the PATH entry that links to
// this binary, which outlives a package upgrade, or the binary itself.
func selfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return stablePath(exe, exec.LookPath), nil
}

// stablePath is the PATH entry for exe's name when it is the same file, or exe.
func stablePath(exe string, lookPath func(string) (string, error)) string {
	p, err := lookPath(filepath.Base(exe))
	if err != nil {
		return exe
	}
	p, err = filepath.Abs(p)
	if err != nil || p == exe {
		return exe
	}
	want, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	got, err := os.Stat(p)
	if err != nil || !os.SameFile(want, got) {
		return exe
	}
	return p
}
