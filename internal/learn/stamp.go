package learn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/micahhausler/recall/internal/review"
)

// stampOf digests the size, mode, and modification time of the file at
// path, or of everything under it when it is a directory, which is how git
// reports a repository of its own.
func stampOf(path string) (string, bool) {
	h := sha256.New()
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00%o\x00%d\n", p, fi.Size(), fi.Mode(), fi.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// stamps records each path git reports changed in a worktree just added,
// which is what a git hook wrote there before the model ran.
func stamps(ctx context.Context, w *review.Worktree) map[string]string {
	rels, err := w.Changed(ctx)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, rel := range rels {
		if s, ok := stampOf(filepath.Join(w.Dir, filepath.FromSlash(rel))); ok {
			out[rel] = s
		}
	}
	return out
}

// untouched reports whether rel in dir is still as stamps recorded it.
func untouched(before map[string]string, dir, rel string) bool {
	was, ok := before[rel]
	if !ok {
		return false
	}
	now, ok := stampOf(filepath.Join(dir, filepath.FromSlash(rel)))
	return ok && now == was
}
