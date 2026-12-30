package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// macho builds a header, a __LINKEDIT segment command, and its data.
func macho(data []byte) []byte {
	le := binary.LittleEndian
	b := make([]byte, 256)
	le.PutUint32(b, magic64)
	le.PutUint32(b[16:], 1)
	le.PutUint32(b[20:], 72)
	seg := b[headerSize:]
	le.PutUint32(seg, lcSegment64)
	le.PutUint32(seg[4:], 72)
	copy(seg[8:], "__LINKEDIT")
	le.PutUint64(seg[32:], uint64(len(data))) // vmsize
	le.PutUint64(seg[40:], uint64(len(b)))    // fileoff
	le.PutUint64(seg[48:], uint64(len(data))) // filesize
	return append(b, data...)
}

func sign(b, sig []byte) []byte {
	le := binary.LittleEndian
	b = bytes.Clone(b)
	cmd := b[headerSize+72:]
	le.PutUint32(cmd, lcCodeSignature)
	le.PutUint32(cmd[4:], signatureCmdSize)
	le.PutUint32(cmd[8:], uint32(len(b)))
	le.PutUint32(cmd[12:], uint32(len(sig)))
	le.PutUint32(b[16:], 2)
	le.PutUint32(b[20:], 72+signatureCmdSize)
	b = append(b, sig...)
	seg := b[headerSize:]
	le.PutUint64(seg[48:], uint64(len(b))-le.Uint64(seg[40:]))
	le.PutUint64(seg[32:], 0x4000)
	return b
}

func TestNormalizeIgnoresTheSignature(t *testing.T) {
	plain := macho([]byte("symbols"))
	want, err := normalize(bytes.Clone(plain))
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []string{"ad hoc", "a longer developer signature"} {
		got, err := normalize(sign(plain, []byte(sig)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("signed with %q: normalized bytes differ", sig)
		}
	}
	changed, err := normalize(sign(macho([]byte("Symbols")), []byte("ad hoc")))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(changed, want) {
		t.Error("a changed byte of data went unnoticed")
	}
}

func TestNormalizeRejects(t *testing.T) {
	for name, b := range map[string][]byte{
		"empty":                    nil,
		"not mach-o":               bytes.Repeat([]byte("x"), 64),
		"data after the signature": append(sign(macho(nil), []byte("sig")), 'x'),
		"truncated":                macho(nil)[:40],
	} {
		if _, err := normalize(b); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
