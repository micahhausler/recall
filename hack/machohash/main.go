// Command machohash prints a SHA-256 of each thin 64-bit Mach-O that ignores
// its code signature, so a signed binary compares equal to a rebuild of it.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
)

func main() {
	for _, name := range os.Args[1:] {
		b, err := os.ReadFile(name)
		if err == nil {
			b, err = normalize(b)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "machohash: %s: %v\n", name, err)
			os.Exit(1)
		}
		fmt.Printf("%x  %s\n", sha256.Sum256(b), name)
	}
}

const (
	magic64          = 0xfeedfacf
	headerSize       = 32
	lcSegment64      = 0x19
	lcCodeSignature  = 0x1d
	signatureCmdSize = 16
)

// normalize drops the signature and its load command from b, in place, the way
// golang.org/x/build/cmd/gorebuild does.
func normalize(b []byte) ([]byte, error) {
	le := binary.LittleEndian
	if len(b) < headerSize || le.Uint32(b) != magic64 {
		return nil, errors.New("not a thin 64-bit Mach-O")
	}
	n, size := le.Uint32(b[16:]), int(le.Uint32(b[20:]))
	end := headerSize + size
	if end > len(b) {
		return nil, errors.New("truncated load commands")
	}
	linkedit, sig := -1, -1
	for i, off := uint32(0), headerSize; i < n; i++ {
		if off+8 > end {
			return nil, errors.New("truncated load commands")
		}
		cmd, sz := le.Uint32(b[off:]), int(le.Uint32(b[off+4:]))
		if sz < 8 || off+sz > end {
			return nil, errors.New("bad load command size")
		}
		if cmd == lcSegment64 && sz >= 72 && bytes.HasPrefix(b[off+8:off+24], []byte("__LINKEDIT\x00")) {
			linkedit = off
		}
		if cmd == lcCodeSignature && sz == signatureCmdSize {
			sig = off
		}
		off += sz
	}
	if linkedit < 0 {
		return nil, errors.New("no __LINKEDIT segment")
	}
	if sig >= 0 {
		dataoff, datasize := int(le.Uint32(b[sig+8:])), int(le.Uint32(b[sig+12:]))
		if dataoff < end || dataoff+datasize != len(b) {
			return nil, errors.New("signature is not at the end of the file")
		}
		b = b[:dataoff]
		le.PutUint64(b[linkedit+48:], uint64(dataoff)-le.Uint64(b[linkedit+40:])) // filesize
		copy(b[sig:end], b[sig+signatureCmdSize:end])
		clear(b[end-signatureCmdSize : end])
		le.PutUint32(b[16:], n-1)
		le.PutUint32(b[20:], uint32(size-signatureCmdSize))
	}
	// Go links vmsize equal to filesize; signing tools round it up to a page.
	copy(b[linkedit+32:linkedit+40], b[linkedit+48:linkedit+56])
	return b, nil
}
