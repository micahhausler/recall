package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Cache reads analysis/ objects through the local copy Pending keeps: an
// object Pending uploaded or already fetched is read from disk, and a
// remote read is kept there for the next run. Writes, lists, every other
// key, and every remote error go to the remote as they would without it.
type Cache struct {
	Store
	local *FS
	marks string
}

// NewCache reads remote's analysis/ objects through dir, with marks
// holding a marker per key already uploaded, as NewPending lays them out.
func NewCache(dir, marks string, remote Store) (*Cache, error) {
	for _, d := range []string{dir, marks} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return nil, err
		}
	}
	return &Cache{Store: remote, local: &FS{root: dir, private: true}, marks: marks}, nil
}

func (c *Cache) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if !pendingKey(key) {
		return c.Store.Get(ctx, key)
	}
	if c.uploaded(ctx, key) {
		if rc, err := c.local.Get(ctx, key); err == nil {
			return rc, nil
		}
	}
	data, err := fetch(ctx, c.Store, c.local, c.marks, key)
	var partial readErr
	if errors.As(err, &partial) {
		// The remote's own Get fails the same way: on the read.
		return io.NopCloser(io.MultiReader(bytes.NewReader(data), failingReader{partial.error})), nil
	}
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

// uploaded reports a whole local copy the remote holds too.
func (c *Cache) uploaded(ctx context.Context, key string) bool {
	if info, err := c.local.Head(ctx, key); err != nil || info.Size == 0 {
		return false
	}
	_, err := os.Stat(filepath.Join(c.marks, filepath.FromSlash(key)))
	return err == nil
}
