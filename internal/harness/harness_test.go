package harness

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"path"
	"strings"
	"testing"
	"time"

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

// member is one file in a test archive.
type member struct {
	name, body string
	mod        time.Time
}

func tarZst(t *testing.T, names ...string) []byte {
	t.Helper()
	members := make([]member, len(names))
	for i, name := range names {
		members[i] = member{name: name, body: "one two"}
	}
	return tarZstOf(t, members...)
}

func tarZstOf(t *testing.T, members ...member) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, m := range members {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.body)), ModTime: m.mod}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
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

// byBase names a session by its file name, as the adapters do.
type byBase struct{ lines }

func (byBase) SessionID(p string) (string, bool) {
	return strings.TrimSuffix(path.Base(p), ".jsonl"), strings.HasSuffix(p, ".jsonl")
}

// A session the archive holds at two paths is read once, from its newest
// copy, and of two as new, the fuller one.
func TestReadTarZstReadsASessionHeldAtTwoPathsOnce(t *testing.T) {
	older := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	newer := older.Add(24 * time.Hour)
	for _, tc := range []struct {
		name    string
		members []member
	}{
		{"the newer copy first", []member{
			{"p/a.jsonl", "one two three", newer}, {"p/b.jsonl", "one", older}, {"q/copy/a.jsonl", "one two", older}}},
		{"the newer copy last", []member{
			{"p/a.jsonl", "one two", older}, {"p/b.jsonl", "one", older}, {"q/copy/a.jsonl", "one two three", newer}}},
		{"both as new", []member{
			{"p/a.jsonl", "one two", newer}, {"p/b.jsonl", "one", older}, {"q/copy/a.jsonl", "one two three", newer}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evs, err := ReadTarZstFrom(byBase{}, bytes.NewReader(tarZstOf(t, tc.members...)), "laptop-a")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range evs {
				got = append(got, e.Session+":"+e.Text)
			}
			if want := "a:one a:two a:three b:one"; strings.Join(got, " ") != want {
				t.Errorf("events = %q, want %q", strings.Join(got, " "), want)
			}
		})
	}
}
