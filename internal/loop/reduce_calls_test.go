package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/store"
)

// seedWindow stores n observations and n rule-hit records under the stub harness.
func seedWindow(t *testing.T, st store.Store, n int) {
	t.Helper()
	ctx := context.Background()
	for i := range n {
		so := learn.SessionObservations{Fingerprint: fmt.Sprintf("f%d", i), Harness: "stub", Host: "laptop-b",
			Session: fmt.Sprintf("s%d", i), ObservedAt: "2026-11-18T10:00:00Z",
			FirstEvent: "2026-11-18T09:00:00Z", LastEvent: "2026-11-18T09:30:00Z", Prompts: 1,
			Observations: []learn.Observation{{Category: "correction", Text: fmt.Sprintf("lesson %d", i%4)}}}
		sh := learn.SessionHits{Fingerprint: fmt.Sprintf("h%d", i), Harness: "stub", Host: "laptop-b", Session: fmt.Sprintf("s%d", i)}
		for key, v := range map[string]any{
			fmt.Sprintf("analysis/stub/s%d-f%d.json", i, i):      so,
			fmt.Sprintf("analysis/hits/stub/s%d-h%d.json", i, i): sh,
		} {
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.PutIfAbsent(ctx, key, strings.NewReader(string(data))); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A reduce on an s3 store reads each analysis/ object from the store once;
// the next reduce reads them from this machine's copy.
func TestReduceReadsTheWindowOnce(t *testing.T) {
	f := newFixture(t, nil)
	f.env.Settings.Store.Kind = "s3"
	const n = 40
	seedWindow(t, f.st, n)
	cs := store.NewCounting(f.st)
	f.env.OpenStore = func(context.Context) (store.Store, error) { return cs, nil }
	ctx := context.Background()
	var texts []string
	for run, want := range []int{2 * n, 0} {
		cs.Reset()
		got, err := Candidates(ctx, f.env)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, got)
		if got := cs.Calls("Get", "analysis/"); got != want {
			t.Errorf("reduce %d: %d analysis/ Gets, want %d", run+1, got, want)
		}
		if got := cs.Calls("Head", "analysis/"); got != 0 {
			t.Errorf("reduce %d: %d analysis/ Heads, want 0", run+1, got)
		}
	}
	if texts[0] == "" || strings.Contains(texts[0], "none in the window") || texts[0] != texts[1] {
		t.Errorf("the cached reduce read other candidates:\n%s\nthen\n%s", texts[0], texts[1])
	}
}
