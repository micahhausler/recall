package harness

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/micahhausler/recall/internal/events"
)

// lines reads each member as one event per line and fails a member whose
// session is bad.
type lines struct {
	Harness
	bad string
}

func (lines) Name() string { return "lines" }

func (lines) SessionID(path string) (string, bool) {
	return strings.TrimSuffix(path, ".jsonl"), strings.HasSuffix(path, ".jsonl")
}

func (l lines) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	if session == l.bad {
		return nil, errors.New("unreadable")
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var out []events.Event
	for _, t := range strings.Fields(string(b)) {
		out = append(out, events.Event{Session: session, Host: host, Text: t})
	}
	return out, nil
}

func tarZst(t *testing.T, members ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, name := range members {
		body := "one two"
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReadTarZstSkippingReadsPastAnUnreadableSession(t *testing.T) {
	week := tarZst(t, "a.jsonl", "bad.jsonl", "c.jsonl")
	h := lines{bad: "bad"}

	var skipped []string
	evs, err := ReadTarZstSkipping(h, bytes.NewReader(week), "laptop-a", func(member string, err error) {
		skipped = append(skipped, member+": "+err.Error())
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]int{}
	for _, e := range evs {
		sessions[e.Session]++
	}
	if len(sessions) != 2 || sessions["a"] != 2 || sessions["c"] != 2 {
		t.Errorf("sessions read = %v, want a and c", sessions)
	}
	if len(skipped) != 1 || skipped[0] != "bad.jsonl: unreadable" {
		t.Errorf("skipped = %q", skipped)
	}

	if _, err := ReadTarZstFrom(h, bytes.NewReader(week), "laptop-a"); err == nil || !strings.Contains(err.Error(), "bad.jsonl") {
		t.Errorf("ReadTarZstFrom = %v, want it to fail on bad.jsonl", err)
	}
}

func TestReadTarZstSkippingFailsOnABrokenStream(t *testing.T) {
	week := tarZst(t, "a.jsonl", "c.jsonl")
	_, err := ReadTarZstSkipping(lines{}, bytes.NewReader(week[:len(week)/2]), "laptop-a", func(string, error) {
		t.Error("a broken stream was skipped as one session")
	})
	if err == nil {
		t.Error("a truncated archive read without error")
	}
}
