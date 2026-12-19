package loop

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness/adapters"
)

// A session held at two paths is read once, from its newest transcript, by
// the readers beside observe too: the events the skill counts read, and
// the transcript a replay loads.
func TestEveryReaderReadsASessionHeldAtTwoPathsOnce(t *testing.T) {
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
	for _, file := range []struct {
		path, content string
		age           time.Duration
	}{
		{"-home-you-a/sess-b/remote-control/sess-a.jsonl", archivedTranscript(ts), 36 * time.Hour},
		{"-home-you-w/sess-a.jsonl", archivedTranscript(ts) + archivedTranscript(ts), 24 * time.Hour},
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
	prompts := func(evs []events.Event) int {
		n := 0
		for _, e := range evs {
			if e.Kind == events.UserPrompt {
				n++
			}
		}
		return n
	}
	evs, err := ReadEvents(f.env, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if n := prompts(evs); n != 2 {
		t.Errorf("ReadEvents read %d prompts, want the newest transcript's 2", n)
	}
	evs, ok := sessionLoader(f.env)("claude", "sess-a")
	if n := prompts(evs); !ok || n != 2 {
		t.Errorf("a replay loaded %d prompts (found %v), want the newest transcript's 2", n, ok)
	}
}
