package store

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// Kinds lists the registered backends, and Open's error names them.
func TestKinds(t *testing.T) {
	kinds := Kinds()
	if !slices.Contains(kinds, "fs") || !slices.Contains(kinds, "s3") || !slices.IsSorted(kinds) {
		t.Errorf("Kinds = %v", kinds)
	}
	_, err := Open(context.Background(), config.StoreSettings{Kind: "nope"})
	if err == nil || !strings.HasSuffix(err.Error(), "have "+strings.Join(kinds, ", ")) {
		t.Errorf("Open(nope) = %v", err)
	}
}

// FS.List walks only the prefix's directory.
func TestFSListStartsAtPrefixDirectory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	f, err := NewFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{
		"analysis/hits/claude/sess-a-1.json",
		"analysis/hits/claude/sess-a-2.json",
		"analysis/hits/claude/sess-b-1.json",
		"analysis/hits/codex/sess-a-1.json",
		"claude/laptop-a/2026-W47.tar.zst",
	}
	for _, k := range keys {
		if err := f.PutIfAbsent(ctx, k, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	sibling := filepath.Join(dir, "analysis", "hits", "codex")
	if err := os.Chmod(sibling, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sibling, 0o755) })
	got, err := f.List(ctx, "analysis/hits/claude/sess-a-")
	if err != nil || !slices.Equal(got, keys[:2]) {
		t.Errorf("List(sess-a-) = %v, %v; want %v", got, err, keys[:2])
	}
	if got, err := f.List(ctx, "analysis/nope/"); err != nil || len(got) != 0 {
		t.Errorf("List(missing dir) = %v, %v", got, err)
	}
	if got, err := f.List(ctx, "claude/laptop-a/2026-W47.tar.zst/x/"); err != nil || len(got) != 0 {
		t.Errorf("List(under a file) = %v, %v", got, err)
	}
	if got, err := f.List(ctx, "claude/"); err != nil || !slices.Equal(got, keys[4:]) {
		t.Errorf("List(claude/) = %v, %v", got, err)
	}
	os.Chmod(sibling, 0o755)
	if got, err := f.List(ctx, ""); err != nil || !slices.Equal(got, keys) {
		t.Errorf("List(\"\") = %v, %v", got, err)
	}
}
