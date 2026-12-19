package store

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCacheContract(t *testing.T) {
	root := t.TempDir()
	c, err := NewCache(filepath.Join(root, "pending"), filepath.Join(root, "uploaded"), NewMem())
	if err != nil {
		t.Fatal(err)
	}
	contract(t, c)
}

// A Cache reads an uploaded or fetched analysis/ object from disk, and
// asks the remote for anything else.
func TestCacheReadsAnalysisOnce(t *testing.T) {
	ctx := context.Background()
	remote := NewCounting(NewMem())
	p, dir, marks := newTestPending(t, remote)
	for key, body := range map[string]string{"analysis/claude/a.json": "a", "analysis/claude/b.json": "b", "ledger/1.json": "l"} {
		if err := remote.PutIfAbsent(ctx, key, strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	// Written and uploaded here.
	if err := p.PutIfAbsent(ctx, "analysis/claude/mine.json", strings.NewReader("m")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Upload(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// Written here, waiting: the remote's copy is the one read.
	if err := p.local.PutIfAbsent(ctx, "analysis/claude/b.json", strings.NewReader("waiting")); err != nil {
		t.Fatal(err)
	}
	c, err := NewCache(dir, marks, remote)
	if err != nil {
		t.Fatal(err)
	}
	remote.Reset()
	for range 3 {
		for key, want := range map[string]string{"analysis/claude/a.json": "a", "analysis/claude/b.json": "b", "analysis/claude/mine.json": "m", "ledger/1.json": "l"} {
			if got := get(t, c, key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
	}
	for key, want := range map[string]int{"analysis/claude/a.json": 1, "analysis/claude/b.json": 3, "analysis/claude/mine.json": 0, "ledger/1.json": 3} {
		if got := remote.Calls("Get", key); got != want {
			t.Errorf("%s: %d remote Gets, want %d", key, got, want)
		}
	}
}

// A Cache returns a remote failure instead of reading it as missing.
func TestCacheReturnsRemoteErrors(t *testing.T) {
	root := t.TempDir()
	c, err := NewCache(filepath.Join(root, "pending"), filepath.Join(root, "uploaded"), downStore{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(context.Background(), "analysis/claude/a.json"); !errors.Is(err, errDown) {
		t.Errorf("Get = %v, want the remote's error", err)
	}
	if _, err := c.List(context.Background(), "analysis/claude/"); !errors.Is(err, errDown) {
		t.Errorf("List = %v, want the remote's error", err)
	}
}

// unsizedStore is a Mem whose Get bodies don't carry their size.
type unsizedStore struct{ *Mem }

func (s unsizedStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	data, err := readAll(ctx, s.Mem, key)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader(string(data))), nil
}

// brokenBodyStore is a Mem whose Get bodies fail partway.
type brokenBodyStore struct{ *Mem }

func (s brokenBodyStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader("{"), failingReader{errDown})), nil
}

func newTestCache(t *testing.T, remote Store) (*Cache, string, string) {
	t.Helper()
	root := t.TempDir()
	dir, marks := filepath.Join(root, "pending"), filepath.Join(root, "uploaded")
	c, err := NewCache(dir, marks, remote)
	if err != nil {
		t.Fatal(err)
	}
	return c, dir, marks
}

// A body without its size costs one Head on the first read, then none.
func TestCacheSizesAnUnsizedBodyOnce(t *testing.T) {
	ctx := context.Background()
	mem := NewMem()
	if err := mem.PutIfAbsent(ctx, "analysis/claude/a.json", strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
	remote := NewCounting(unsizedStore{mem})
	c, _, _ := newTestCache(t, remote)
	for range 3 {
		if got := get(t, c, "analysis/claude/a.json"); got != "a" {
			t.Errorf("get = %q", got)
		}
	}
	if g, h := remote.Calls("Get", ""), remote.Calls("Head", ""); g != 1 || h != 1 {
		t.Errorf("%d Gets and %d Heads, want 1 each", g, h)
	}
}

// A body that fails partway fails on the read, as the remote's own does,
// and keeps nothing.
func TestCacheFailsABrokenBodyOnRead(t *testing.T) {
	ctx := context.Background()
	c, dir, marks := newTestCache(t, brokenBodyStore{NewMem()})
	rc, err := c.Get(ctx, "analysis/claude/a.json")
	if err != nil {
		t.Fatalf("Get = %v, want the error on the read", err)
	}
	if _, err := io.ReadAll(rc); !errors.Is(err, errDown) {
		t.Errorf("read = %v, want the remote's error", err)
	}
	for _, d := range []string{dir, marks} {
		if _, err := os.Stat(filepath.Join(d, "analysis", "claude", "a.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a broken body left %s: %v", d, err)
		}
	}
}

// A mark with no object reads the remote once and keeps it; an empty
// object is a write in flight, so its key reads the remote each time.
func TestCacheReadsTheRemoteForAMarkWithoutAnObject(t *testing.T) {
	ctx := context.Background()
	remote := NewCounting(NewMem())
	for _, key := range []string{"analysis/claude/none.json", "analysis/claude/empty.json"} {
		if err := remote.PutIfAbsent(ctx, key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	c, dir, marks := newTestCache(t, remote)
	for _, key := range []string{"analysis/claude/none.json", "analysis/claude/empty.json"} {
		if err := mark(marks, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "analysis", "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "analysis", "claude", "empty.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	remote.Reset()
	for range 2 {
		for _, key := range []string{"analysis/claude/none.json", "analysis/claude/empty.json"} {
			if got := get(t, c, key); got != "x" {
				t.Errorf("%s = %q", key, got)
			}
		}
	}
	if got := remote.Calls("Get", "analysis/claude/none.json"); got != 1 {
		t.Errorf("none.json: %d remote Gets, want 1", got)
	}
	if got := remote.Calls("Get", "analysis/claude/empty.json"); got != 2 {
		t.Errorf("empty.json: %d remote Gets, want 2", got)
	}
}

// After an upload finds the store holding other content, the local copy
// is the store's.
func TestCacheReadsTheStoresCopyAfterAConflict(t *testing.T) {
	ctx := context.Background()
	remote := NewMem()
	if err := remote.PutIfAbsent(ctx, "analysis/claude/a.json", strings.NewReader("theirs")); err != nil {
		t.Fatal(err)
	}
	p, dir, marks := newTestPending(t, remote)
	if err := p.local.PutIfAbsent(ctx, "analysis/claude/a.json", strings.NewReader("ours")); err != nil {
		t.Fatal(err)
	}
	var warn strings.Builder
	if _, err := p.Upload(ctx, &warn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warn.String(), "kept the store's copy") {
		t.Errorf("warning = %q", warn.String())
	}
	c, err := NewCache(dir, marks, downStore{})
	if err != nil {
		t.Fatal(err)
	}
	if got := get(t, c, "analysis/claude/a.json"); got != "theirs" {
		t.Errorf("get = %q, want the store's copy", got)
	}
}
