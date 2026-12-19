package loop

import (
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/harness/adapters"
)

// An empty transcript never replaces a copy of the session that holds
// something, whichever is newer and whichever is listed first.
func TestOnePerSessionKeepsATranscriptOverAnEmptyCopy(t *testing.T) {
	h, err := adapters.Open(config.HarnessClaude, config.HarnessSettings{Source: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	older := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	full := harness.SessionFile{Path: "/home/you/.claude/projects/p/sess-a.jsonl", ModTime: older, Size: 120}
	empty := harness.SessionFile{Path: "/home/you/.claude/projects/q/sess-b/remote-control/sess-a.jsonl", ModTime: older.Add(24 * time.Hour)}
	for name, in := range map[string][]harness.SessionFile{
		"the empty copy last":  {full, empty},
		"the empty copy first": {empty, full},
	} {
		got := onePerSession(h, in)
		if len(got) != 1 || got[0].Path != full.Path {
			t.Errorf("%s: kept %+v, want the transcript that holds something", name, got)
		}
	}
}
