package loop

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
)

// stubHarness keeps each session as <dir>/<id>.jsonl, one events.Event per line.
type stubHarness struct{ dir string }

var errStub = errors.New("stubHarness: not implemented")

func (h stubHarness) Name() string      { return "stub" }
func (h stubHarness) SourceDir() string { return h.dir }
func (h stubHarness) WeekFiles(start, end time.Time) ([]string, error) {
	return nil, errStub
}
func (h stubHarness) Inventory(ctx context.Context, dir string) (harness.Inventory, error) {
	return harness.Inventory{}, errStub
}
func (h stubHarness) ContextFiles() []string { return nil }

func (h stubHarness) Sessions() ([]string, error) {
	return filepath.Glob(filepath.Join(h.dir, "*.jsonl"))
}

func (h stubHarness) SessionID(path string) (string, bool) {
	return strings.CutSuffix(filepath.Base(path), ".jsonl")
}

func (h stubHarness) ReadSessionFile(path, host string) ([]events.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	id, _ := h.SessionID(path)
	return h.ReadSession(f, id, host)
}

func (h stubHarness) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	var out []events.Event
	dec := json.NewDecoder(r)
	for dec.More() {
		var e events.Event
		if err := dec.Decode(&e); err != nil {
			return nil, err
		}
		e.Harness, e.Session, e.Host = h.Name(), session, host
		out = append(out, e)
	}
	return out, nil
}

func (h stubHarness) Memories() ([]harness.Memory, error) { return nil, nil }

var _ harness.Harness = stubHarness{}

func stubSession(text, ts string) string {
	b, _ := json.Marshal(events.Event{Kind: events.UserPrompt, Timestamp: ts, Text: text})
	return string(b) + "\n"
}

type fixture struct {
	env *Env
	st  *store.Mem
	h   stubHarness
	got []Event
}

func newFixture(t *testing.T, sessions map[string]string) *fixture {
	t.Helper()
	home := t.TempDir()
	settings, err := (&config.Config{}).Settings(home, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	settings.Learn.RepoNotes = ""
	h := stubHarness{dir: filepath.Join(home, "sessions")}
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, content := range sessions {
		if err := os.WriteFile(filepath.Join(h.dir, id+".jsonl"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{st: store.NewMem(), h: h}
	f.env = &Env{
		Home: home, Settings: settings, Harnesses: []harness.Harness{h},
		Clock:     &clock.Fake{T: time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)},
		OpenStore: func(context.Context) (store.Store, error) { return f.st, nil },
		Out:       io.Discard, Log: io.Discard,
		Report: func(ev Event) { f.got = append(f.got, ev) },
	}
	return f
}

// weekTarZst builds one week's archive the way archive-chats uploads it.
func weekTarZst(t *testing.T, sessions map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for name, content := range sessions {
		hdr := &tar.Header{Name: "p/" + name + ".jsonl", Mode: 0o644, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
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

func archivedTranscript(ts string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"cwd":"/home/you/w","entrypoint":"cli","message":{"role":"user","content":"map my history"}}
{"type":"assistant","timestamp":%q,"message":{"model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}}
`, ts, ts)
}

// Done-when for the full-history recalculation: --archives maps this host's
// own archived sessions when their transcripts are gone from disk, while a
// session still on disk keeps reading from disk, and other hosts' sessions
// are read as before.
func TestArchivesMapThisHostsSessionsGoneFromDisk(t *testing.T) {
	f := newFixture(t, nil)
	if err := os.MkdirAll(filepath.Join(f.env.Home, ".claude", "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	hs, err := adapters.Enabled(f.env.Settings)
	if err != nil {
		t.Fatal(err)
	}
	var claude harness.Harness
	for _, h := range hs {
		if h.Name() == "claude" {
			claude = h
		}
	}
	if claude == nil {
		t.Fatal("the claude adapter isn't enabled")
	}
	ctx := context.Background()
	when := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	ts := when.Format(time.RFC3339)
	y, w := when.ISOWeek()
	week := archive.Week{Year: y, Num: w}
	mine := weekTarZst(t, map[string]string{
		"sess-on-disk": archivedTranscript(ts),
		"sess-gone":    archivedTranscript(ts),
	})
	if err := f.st.PutIfAbsent(ctx, archive.Key("claude", "laptop-a", week), bytes.NewReader(mine)); err != nil {
		t.Fatal(err)
	}
	theirs := weekTarZst(t, map[string]string{"sess-remote": archivedTranscript(ts)})
	if err := f.st.PutIfAbsent(ctx, archive.Key("claude", "laptop-b", week), bytes.NewReader(theirs)); err != nil {
		t.Fatal(err)
	}

	cutoffTime := f.env.Clock.Now().AddDate(0, 0, -30)
	cutoff := cutoffTime.UTC().Format("2006-01-02T15:04:05Z")
	mapperFn := func(host string) *learn.Mapper { return &learn.Mapper{Host: host} }
	skipped := 0
	p := &ObservePass{env: f.env, st: f.st, cutoffTime: cutoffTime}
	err = p.archiveJobs(ctx, claude, cutoff, mapperFn, map[string]bool{"sess-on-disk": true}, &skipped)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	p.Each(func(s PlannedSession) { got[s.Session] = s.Mapper.Host })
	if got["sess-gone"] != "laptop-a" {
		t.Errorf("this host's archived session wasn't mapped: jobs = %v", got)
	}
	if got["sess-remote"] != "laptop-b" {
		t.Errorf("another host's archived session wasn't mapped: jobs = %v", got)
	}
	if _, ok := got["sess-on-disk"]; ok {
		t.Error("a session still on disk was read from the archive too")
	}
}

// A session's event carries its tokens and credits, not only dollars.
func TestObservedSessionCarriesSpend(t *testing.T) {
	use := model.Usage{InputTokens: 1000, OutputTokens: 50, Credits: 0.25}
	m := &learn.Mapper{Store: store.NewMem(), Model: "haiku", Host: "laptop-a",
		Runner: &model.Fake{Response: "Observation[context]: Repos live under a GOPATH-style tree.\n", Usage: use},
		Clock:  &clock.Fake{T: time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)}}
	evs := []events.Event{{Harness: "claude", Session: "s1", Timestamp: "2026-11-01T00:00:01Z", Kind: events.UserPrompt, Text: "ship it"}}
	var got []Event
	r := &mapRun{report: func(ev Event) { got = append(got, ev) }}
	r.work(context.Background(), newJob(m, "claude", "s1", evs))
	want := SessionObserved{Done: 1, Label: "claude/s1 @laptop-a", Observations: 1, Usage: use}
	if len(got) != 1 {
		t.Fatalf("events = %v, want one", got)
	}
	if o, ok := got[0].(SessionObserved); !ok || o.Done != want.Done || o.Label != want.Label ||
		o.Observations != want.Observations || o.Hits != 0 || o.Usage != want.Usage {
		t.Errorf("event = %+v, want %+v", got[0], want)
	}
}

// Workers report each session under the pass's lock, so Done counts up.
func TestExecuteReportsSessionsInOrder(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	sessions := map[string]string{}
	for i := range 8 {
		sessions[fmt.Sprintf("sess-%d", i)] = stubSession(fmt.Sprintf("run go vet before you say it's done, take %d", i), ts)
	}
	f := newFixture(t, sessions)
	f.env.Settings.Learn.ObserveWorkers = 4
	fake := &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}
	ctx := context.Background()
	p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: fake, Since: f.env.Clock.Now().AddDate(0, 0, -30)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Execute(ctx, nil)
	if err != nil || res.Observed != 8 {
		t.Fatalf("Execute = %+v, %v; want 8 observed", res, err)
	}
	var done []int
	for _, ev := range f.got {
		if o, ok := ev.(SessionObserved); ok {
			done = append(done, o.Done)
		}
	}
	if len(done) != 8 {
		t.Fatalf("SessionObserved events = %v, want 8", done)
	}
	for i, d := range done {
		if d != i+1 {
			t.Errorf("Done = %v, want 1 through 8 in order", done)
			break
		}
	}
}
