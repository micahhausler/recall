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
	"sync"
	"sync/atomic"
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
type stubHarness struct {
	dir   string
	reads *atomic.Int32
}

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

func (h stubHarness) Sessions() ([]harness.SessionFile, error) {
	paths, err := filepath.Glob(filepath.Join(h.dir, "*.jsonl"))
	var out []harness.SessionFile
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			out = append(out, harness.SessionFile{Path: p, ModTime: st.ModTime(), Size: st.Size()})
		}
	}
	return out, err
}

func (h stubHarness) SessionID(path string) (string, bool) {
	return strings.CutSuffix(filepath.Base(path), ".jsonl")
}

func (h stubHarness) ReadSessionFile(path, host string) ([]events.Event, error) {
	h.reads.Add(1)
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
	h := stubHarness{dir: filepath.Join(home, "sessions"), reads: new(atomic.Int32)}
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
	p := &ObservePass{env: f.env, st: f.st, cutoffTime: cutoffTime, run: &mapRun{window: &sessionWindow{cutoff: cutoff}}}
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
	r := &mapRun{report: func(ev Event) { got = append(got, ev) }, window: &sessionWindow{all: true}}
	r.work(context.Background(), newJob(m, "claude", "s1", "s1", archived(evs)))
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

// setMtime dates a fixture session's file.
func (f *fixture) setMtime(t *testing.T, id string, mt time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(f.h.dir, id+".jsonl"), mt, mt); err != nil {
		t.Fatal(err)
	}
}

// A file unchanged since before a bounded window is never opened.
func TestObserveSkipsFilesOlderThanWindow(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	for _, tc := range []struct {
		name  string
		since time.Time
		reads int32
	}{
		{"30d", time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), 1},
		{"all", time.Time{}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, map[string]string{"sess-new": stubSession("new", ts), "sess-old": stubSession("old", ts)})
			now := f.env.Clock.Now()
			f.setMtime(t, "sess-new", now.Add(-24*time.Hour))
			f.setMtime(t, "sess-old", now.AddDate(0, 0, -60))
			ctx := context.Background()
			p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}, Since: tc.since})
			if err != nil {
				t.Fatal(err)
			}
			if f.h.reads.Load() != 0 {
				t.Errorf("planning read %d files, want 0", f.h.reads.Load())
			}
			if _, err := p.Execute(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if got := f.h.reads.Load(); got != tc.reads {
				t.Errorf("files read = %d, want %d", got, tc.reads)
			}
		})
	}
}

// --limit picks the newest files before any is read.
func TestObserveLimitReadsOnlyLimitFiles(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	sessions := map[string]string{}
	for i := range 5 {
		sessions[fmt.Sprintf("sess-%d", i)] = stubSession(fmt.Sprintf("take %d", i), ts)
	}
	f := newFixture(t, sessions)
	now := f.env.Clock.Now()
	for i := range 5 {
		f.setMtime(t, fmt.Sprintf("sess-%d", i), now.Add(-time.Duration(i+1)*time.Hour))
	}
	ctx := context.Background()
	fake := &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}
	p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: fake, Since: now.AddDate(0, 0, -30), Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Execute(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.h.reads.Load(); got != 2 || res.Observed != 2 {
		t.Errorf("files read = %d, observed = %d; want 2 and 2", got, res.Observed)
	}
	var labels []string
	for _, ev := range f.got {
		if o, ok := ev.(SessionObserved); ok {
			labels = append(labels, o.Label)
		}
	}
	for _, l := range labels {
		if !strings.HasPrefix(l, "stub/sess-0 ") && !strings.HasPrefix(l, "stub/sess-1 ") {
			t.Errorf("observed %q, want the two newest", l)
		}
	}
}

// An undated session changed inside a bounded window is counted once,
// after the workers finish, and still advances progress.
func TestObserveUndatedSkippedAfterWorkers(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	f := newFixture(t, map[string]string{"sess-dated": stubSession("dated", ts), "sess-undated": stubSession("undated", "")})
	now := f.env.Clock.Now()
	f.setMtime(t, "sess-dated", now.Add(-2*time.Hour))
	f.setMtime(t, "sess-undated", now.Add(-time.Hour))
	ctx := context.Background()
	fake := &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}
	p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: fake, Since: now.AddDate(0, 0, -30)})
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu         sync.Mutex
		calls, top int
		totals     = map[int]bool{}
	)
	res, err := p.Execute(ctx, func(done, total int) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		top = max(top, done)
		totals[total] = true
	})
	if err != nil || res.Observed != 1 || res.Skipped != 0 {
		t.Fatalf("Execute = %+v, %v; want 1 observed, 0 skipped", res, err)
	}
	if calls != 2 || top != 2 || len(totals) != 1 || !totals[2] {
		t.Errorf("progress: %d calls, top done %d, totals %v; want 2 calls reaching 2 of 2", calls, top, totals)
	}
	undated, observedAt := 0, -1
	for i, ev := range f.got {
		switch e := ev.(type) {
		case UndatedSkipped:
			undated++
			if e.N != 1 {
				t.Errorf("UndatedSkipped = %d, want 1", e.N)
			}
			if observedAt < 0 {
				t.Error("UndatedSkipped came before the sessions")
			}
		case SessionObserved:
			observedAt = i
		}
	}
	if undated != 1 {
		t.Errorf("UndatedSkipped emitted %d times, want once", undated)
	}
}

// A file changed within the second the window starts is read, as its
// events are compared to the second.
func TestObserveCutoffComparesWholeSeconds(t *testing.T) {
	start := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	f := newFixture(t, map[string]string{"sess-edge": stubSession("edge", start.Format(time.RFC3339))})
	f.setMtime(t, "sess-edge", start.Add(200*time.Millisecond))
	ctx := context.Background()
	fake := &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}
	p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: fake, Since: start.Add(500 * time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := p.Execute(ctx, nil); err != nil || res.Observed != 1 {
		t.Errorf("Execute = %+v, %v; want 1 observed", res, err)
	}
}

// Each reports and counts nothing, so a later Execute counts once.
func TestEachThenExecuteCountsOnce(t *testing.T) {
	ts := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	f := newFixture(t, map[string]string{"sess-gone": stubSession("gone", ts), "sess-undated": stubSession("undated", "")})
	ctx := context.Background()
	fake := &model.Fake{Response: "Observation[correction]: Run go vet first.\n"}
	p, err := PlanObserve(ctx, f.env, ObserveOptions{Runner: fake, Since: f.env.Clock.Now().AddDate(0, 0, -30)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.h.dir, "sess-gone.jsonl")); err != nil {
		t.Fatal(err)
	}
	p.Each(func(PlannedSession) {})
	if len(f.got) != 0 {
		t.Errorf("Each reported %v", f.got)
	}
	res, err := p.Execute(ctx, nil)
	if err != nil || res.Skipped != 1 {
		t.Errorf("Execute = %+v, %v; want 1 skipped", res, err)
	}
	skipped, undated := 0, 0
	for _, ev := range f.got {
		switch e := ev.(type) {
		case SessionSkipped:
			skipped++
		case UndatedSkipped:
			undated += e.N
		}
	}
	if skipped != 1 || undated != 1 {
		t.Errorf("SessionSkipped %d, UndatedSkipped %d; want 1 and 1", skipped, undated)
	}
}

// failsOn reads like its harness but can't parse bad past its first week,
// nor onDisk in any week.
type failsOn struct {
	harness.Harness
	bad, onDisk string
	seen        int
}

func (h *failsOn) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	if session == h.bad {
		h.seen++
		if h.seen > 1 {
			return nil, errors.New("unreadable")
		}
	}
	if session == h.onDisk {
		return nil, errors.New("unreadable")
	}
	return h.Harness.ReadSession(r, session, host)
}

func TestArchivesReadAWeekPastAnUnreadableSession(t *testing.T) {
	f := newFixture(t, nil)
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
	// sess-bad's older week is a partial copy; its latest won't parse.
	for _, when := range []time.Time{
		time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC),
	} {
		ts := when.Format(time.RFC3339)
		y, w := when.ISOWeek()
		week := weekTarZst(t, map[string]string{
			"sess-good":   archivedTranscript(ts),
			"sess-bad":    archivedTranscript(ts),
			"sess-ondisk": archivedTranscript(ts),
		})
		if err := f.st.PutIfAbsent(ctx, archive.Key("claude", "laptop-b", archive.Week{Year: y, Num: w}), bytes.NewReader(week)); err != nil {
			t.Fatal(err)
		}
	}
	h := failsOn{Harness: claude, bad: "sess-bad", onDisk: "sess-ondisk"}
	cutoffTime := f.env.Clock.Now().AddDate(0, 0, -30)
	cutoff := cutoffTime.UTC().Format("2006-01-02T15:04:05Z")
	mapperFn := func(host string) *learn.Mapper { return &learn.Mapper{Host: host} }
	undated := 0
	p := &ObservePass{env: f.env, st: f.st, cutoffTime: cutoffTime, run: &mapRun{window: &sessionWindow{cutoff: cutoff}}}
	if err := p.archiveJobs(ctx, &h, cutoff, mapperFn, map[string]bool{"sess-ondisk": true}, &undated); err != nil {
		t.Fatal(err)
	}
	var got []string
	p.Each(func(s PlannedSession) { got = append(got, s.Session) })
	if len(got) != 1 || got[0] != "sess-good" {
		t.Errorf("sessions = %v, want only sess-good", got)
	}
	if p.run.skipped != 1 {
		t.Errorf("skipped = %d, want 1", p.run.skipped)
	}
}

// A session whose transcript sits at two paths, such as a copy the harness
// keeps beside another session, maps once, from its newest transcript.
func TestObserveReadsASessionHeldAtTwoPathsOnce(t *testing.T) {
	f := newFixture(t, nil)
	projects := filepath.Join(f.env.Home, ".claude", "projects")
	hs, err := adapters.Enabled(f.env.Settings)
	if err != nil {
		t.Fatal(err)
	}
	f.env.Harnesses = nil
	for _, h := range hs {
		if h.Name() == "claude" {
			f.env.Harnesses = append(f.env.Harnesses, h)
		}
	}
	if len(f.env.Harnesses) != 1 {
		t.Fatal("the claude adapter isn't enabled")
	}
	now := f.env.Clock.Now()
	ts := now.Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	whole := archivedTranscript(ts) + archivedTranscript(ts)
	for _, file := range []struct {
		path, content string
		age           time.Duration
	}{
		{"-home-you-w/sess-a.jsonl", whole, 24 * time.Hour},
		{"-home-you-x/sess-b/remote-control/sess-a.jsonl", archivedTranscript(ts), 36 * time.Hour},
		{"-home-you-x/sess-b.jsonl", archivedTranscript(ts), 30 * time.Hour},
	} {
		path := filepath.Join(projects, filepath.FromSlash(file.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-file.age), now.Add(-file.age)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := PlanObserve(context.Background(), f.env, ObserveOptions{Runner: &model.Fake{Response: "NONE\n"}, Since: now.AddDate(0, 0, -30)})
	if err != nil {
		t.Fatal(err)
	}
	prompts := map[string][]int{}
	p.Each(func(s PlannedSession) {
		n := 0
		for _, e := range s.Events {
			if e.Kind == events.UserPrompt {
				n++
			}
		}
		prompts[s.Session] = append(prompts[s.Session], n)
	})
	if got := fmt.Sprint(prompts); got != "map[sess-a:[2] sess-b:[1]]" {
		t.Errorf("planned sessions and their prompts = %s, want sess-a once from its newest transcript, and sess-b", got)
	}
}

// The window compares instants, whatever offset or fraction a timestamp
// carries.
func TestInWindowComparesInstants(t *testing.T) {
	cutoff := "2026-11-01T00:00:00Z"
	for ts, want := range map[string]bool{
		"2026-11-01T01:00:00+02:00":   false,
		"2026-10-31T20:00:00-05:00":   true,
		"2026-11-01T00:00:00.500Z":    true,
		"2026-10-31T23:59:59.999999Z": false,
		"2026-11-01T00:00:00Z":        true,
	} {
		if got := InWindow([]events.Event{{Timestamp: ts}}, cutoff); got != want {
			t.Errorf("InWindow(%s) = %v, want %v", ts, got, want)
		}
	}
}
