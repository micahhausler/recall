package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	toml "github.com/pelletier/go-toml/v2"
)

// ErrByHand is a key RemoveKey can't delete by removing its one line.
var ErrByHand = errors.New("delete it by hand")

// errNotOneLine is a value RemoveKey can't delete as one line.
var errNotOneLine = fmt.Errorf("%w: its value isn't on one line of its own", ErrByHand)

// RemovedEncryptError is a file that sets a removed store.encrypt key.
type RemovedEncryptError struct {
	Key    string
	Origin Origin
}

func (e *RemovedEncryptError) Error() string {
	return fmt.Sprintf("%s: %q sets client-side encryption of the archive, a feature recall removed; the bucket's own encryption and access policy protect the store, so delete the key", e.Origin, e.Key)
}

// Removed reports a key in the removed-key table.
func (w Warning) Removed() bool { return w.Replacement != "" }

// Table reports an empty table, not a leaf.
func (w Warning) Table() bool { return w.table }

// RemoveKey deletes a warned key from the file that set it. recall's own
// drop-in is rewritten as Set writes it; in any other file only the key's
// line goes, and only when the rest of the file parses to the same values.
func RemoveKey(w Warning) error { return removeKey(w, true) }

// RemovableKey reports, without writing, whether RemoveKey can delete w:
// ErrByHand when the owner has to.
func RemovableKey(w Warning) error { return removeKey(w, false) }

func removeKey(w Warning, write bool) error {
	setFile := filepath.Base(w.Origin.File) == SetFile && filepath.Base(filepath.Dir(w.Origin.File)) == "config.d"
	// A linked config stays a link: write its target.
	file, err := filepath.EvalSymlinks(w.Origin.File)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var tree map[string]any
	if err := toml.Unmarshal(data, &tree); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	want := deleteKey(tree, w.segs)
	if want == nil {
		return fmt.Errorf("%s: %q isn't set here", file, w.Key)
	}
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	if setFile {
		out, err := toml.Marshal(pruneEmpty(want))
		if err != nil {
			return err
		}
		if !write {
			return nil
		}
		return replaceFile(file, append([]byte(setHeader), out...), fi.Mode().Perm())
	}
	line := keyLines(data)[w.Key]
	if w.table {
		line = keyLines(data)["["+w.Key+"]"]
	}
	if line == 0 {
		return errNotOneLine
	}
	if w.table && commentsUnder(data, line) {
		return fmt.Errorf("%w: comment lines sit under the [%s] header, and deleting it would leave them under the table before", ErrByHand, w.Key)
	}
	out, ok := dropLine(data, line)
	if !ok {
		return errNotOneLine
	}
	var got map[string]any
	if err := toml.Unmarshal(out, &got); err != nil {
		return errNotOneLine
	}
	if !reflect.DeepEqual(pruneEmpty(got), pruneEmpty(want)) {
		return errNotOneLine
	}
	if !write {
		return nil
	}
	return replaceFile(file, out, fi.Mode().Perm())
}

// deleteKey returns a copy of tree without segs, or nil when it isn't there.
func deleteKey(tree map[string]any, segs []string) map[string]any {
	out := make(map[string]any, len(tree))
	for k, v := range tree {
		out[k] = v
	}
	v, ok := out[segs[0]]
	if !ok {
		return nil
	}
	if len(segs) == 1 {
		delete(out, segs[0])
		return out
	}
	sub, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	rest := deleteKey(sub, segs[1:])
	if rest == nil {
		return nil
	}
	out[segs[0]] = rest
	return out
}

// pruneEmpty drops the tables left empty, recursively.
func pruneEmpty(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			sub = pruneEmpty(sub)
			if len(sub) == 0 {
				continue
			}
			v = sub
		}
		out[k] = v
	}
	return out
}

// commentsUnder reports a comment line in the block a table header on
// 1-based line n starts.
func commentsUnder(data []byte, n int) bool {
	lines := bytes.Split(data, []byte("\n"))
	if n > len(lines) || !bytes.HasPrefix(bytes.TrimSpace(lines[n-1]), []byte("[")) {
		return false
	}
	for _, l := range lines[n:] {
		l = bytes.TrimSpace(l)
		if bytes.HasPrefix(l, []byte("[")) {
			return false
		}
		if bytes.HasPrefix(l, []byte("#")) {
			return true
		}
	}
	return false
}

// dropLine removes 1-based line n and its newline.
func dropLine(data []byte, n int) ([]byte, bool) {
	start := 0
	for i := 1; i < n; i++ {
		j := bytes.IndexByte(data[start:], '\n')
		if j < 0 {
			return nil, false
		}
		start += j + 1
	}
	end := len(data)
	if j := bytes.IndexByte(data[start:], '\n'); j >= 0 {
		end = start + j + 1
	}
	if start >= len(data) {
		return nil, false
	}
	return append(append([]byte{}, data[:start]...), data[end:]...), true
}

func replaceFile(file string, data []byte, mode os.FileMode) error {
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
