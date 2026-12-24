package agy

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
)

func fakeCLI(t *testing.T, script string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := cli
	cli = bin
	t.Cleanup(func() { cli = old })
}

func TestInventoryHelpAliasesAndBuiltinSkillFilter(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	source := filepath.Join(root, "brain")
	builtinDir := filepath.Join(root, "builtin", "skills", "antigravity_guide")
	if err := os.MkdirAll(builtinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "SKILL.md"), []byte("---\nname: antigravity-guide\n---\n# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeCLI(t, `
case "$*" in
  *"-p /help"*)
    printf '%s\n' '{"status":"SUCCESS","conversation_id":"","response":"/help\tShow help\n/config (settings)\tEdit config\n/usage (quota, limits)\tShow usage\n"}'
    ;;
  *"-p /skills"*)
    printf '%s\n' '{"status":"SUCCESS","conversation_id":"","response":"antigravity-guide\tBuilt-in guide\nkeep\tKeep lessons\nreview-commit\tReview commits\n"}'
    ;;
  *)
    exit 1
    ;;
esac
`)

	h, err := New(config.HarnessSettings{Source: source, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := h.Inventory(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wantSkills := []string{"keep", "review-commit"}
	if !slices.Equal(inv.Skills, wantSkills) {
		t.Errorf("Skills = %v, want %v", inv.Skills, wantSkills)
	}
	wantCommands := []string{"help", "config", "settings", "usage", "quota", "limits", "antigravity-guide", "keep", "review-commit"}
	if !slices.Equal(inv.Commands, wantCommands) {
		t.Errorf("Commands = %v, want %v", inv.Commands, wantCommands)
	}
}

func TestInventoryErrorAndTimeout(t *testing.T) {
	h, err := New(config.HarnessSettings{Source: filepath.Join(t.TempDir(), "brain"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	fakeCLI(t, `printf '%s\n' '{"status":"ERROR","error":"bad flag"}'`)
	if _, err := h.Inventory(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "bad flag") {
		t.Errorf("error envelope = %v, want bad flag", err)
	}

	oldWait := inventoryWait
	inventoryWait = 100 * time.Millisecond
	t.Cleanup(func() { inventoryWait = oldWait })
	fakeCLI(t, `sleep 5`)
	if _, err := h.Inventory(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout = %v, want timed out", err)
	}
}
