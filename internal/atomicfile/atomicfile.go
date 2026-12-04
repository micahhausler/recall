// Package atomicfile replaces a file so a reader sees the old bytes or the
// new ones, never a torn write.
package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"
)

var seq atomic.Uint64

// Write replaces path with data through a uniquely named temp file in the
// same directory, then a rename; the temp file is removed on any failure.
// perm is masked by the umask, as os.WriteFile's is. A symlink at path is
// replaced, not followed.
func Write(path string, data []byte, perm os.FileMode) (err error) {
	f, err := create(path, perm)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// create makes a new temp file beside path.
func create(path string, perm os.FileMode) (*os.File, error) {
	dir, base := filepath.Split(path)
	prefix := filepath.Join(dir, "."+base+".tmp-"+strconv.Itoa(os.Getpid())+"-")
	for {
		name := prefix + strconv.FormatUint(uint64(time.Now().UnixNano())+seq.Add(1), 36)
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if !errors.Is(err, os.ErrExist) {
			return f, err
		}
	}
}
