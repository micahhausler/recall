package learn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/evidence"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/version"
)

func withVersion(t *testing.T, v string) {
	t.Helper()
	prev := version.Version
	version.Version = v
	t.Cleanup(func() { version.Version = prev })
}

func versionNote() harness.Memory {
	return harness.Memory{Project: "p", Name: "zsh", Session: "s-a",
		Modified: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), Description: "quote separator lines"}
}

func versionItems() []evidence.Item {
	const repo = "example.com/you/project"
	return []evidence.Item{{Source: evidence.SourceReview, Repo: repo, PR: repo + "#7", Author: "reviewer",
		Text: "this re-reads the file every call", When: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}}
}

func TestRecordsCarryRecallVersion(t *testing.T) {
	withVersion(t, "v9.9.9")
	ctx := context.Background()
	st := store.NewMem()
	now := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)

	rules := []Rule{{ID: "r-0001", Text: "Never push without asking.", Created: "2026-01-01"}}
	fake := &model.Fake{Response: "Observation[context]: The owner's repos live under a GOPATH-style tree.\nRule[r-0001]: followed\n"}
	res, err := mapper(st, fake, rules).MapSession(ctx, "claude", "s1",
		[]events.Event{ev(events.UserPrompt, "clone it under the import path")})
	if err != nil || !res.Observed || !res.Judged {
		t.Fatalf("map: err=%v res=%+v", err, res)
	}
	if res.Observations.RecallVersion != "v9.9.9" || res.Hits.RecallVersion != "v9.9.9" {
		t.Errorf("map records version = %q, %q", res.Observations.RecallVersion, res.Hits.RecallVersion)
	}
	keys, err := st.List(ctx, "analysis/")
	if err != nil || len(keys) != 2 {
		t.Fatalf("stored keys = %v, %v; want the observation and the hits record", keys, err)
	}
	for _, k := range keys {
		rc, err := st.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.NewDecoder(rc).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		if raw["recall_version"] != "v9.9.9" {
			t.Errorf("%s recall_version = %v", k, raw["recall_version"])
		}
	}

	if so, ok := MemoryRecord(versionNote(), "claude", "laptop-a", "/home/you", nil, now); !ok || so.RecallVersion != "v9.9.9" {
		t.Errorf("memory record version = %q", so.RecallVersion)
	}
	if recs := EvidenceRecords(versionItems(), "github", now); len(recs) != 1 || recs[0].RecallVersion != "v9.9.9" {
		t.Errorf("evidence records = %+v", recs)
	}

	l := &Ledger{Reviews: []Review{{Kind: "add", Title: "t", Rule: "x", Verdict: "pending", Proposed: "2026-11-04"}}}
	key, err := PutHostReviews(ctx, st, "laptop-a", l, now)
	if err != nil || key == "" {
		t.Fatalf("host reviews: %q, %v", key, err)
	}
	if hr, ok, err := getJSON[HostReviews](ctx, st, key); err != nil || !ok || hr.RecallVersion != "v9.9.9" {
		t.Errorf("host reviews = %+v, %v, %v", hr, ok, err)
	}

	dir := t.TempDir()
	r := &Reducer{Runner: &model.Fake{Response: "NONE\n"}, Model: "opus", Ledger: &Ledger{}, RetireDays: 90,
		Clock: &clock.Fake{T: now}}
	if _, _, err := r.Run(ctx, nil, dir); err != nil {
		t.Fatal(err)
	}
	var run ReduceRecord
	if data, err := os.ReadFile(filepath.Join(dir, reduceFile)); err != nil || json.Unmarshal(data, &run) != nil || run.RecallVersion != "v9.9.9" {
		t.Errorf("reduce.json = %+v, %v", run, err)
	}
}

// An upgrade must not re-observe or re-judge a session, or re-store a note
// or a pull request's evidence.
func TestUpgradeKeepsCacheKeys(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	now := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	rules := []Rule{{ID: "r-0001", Text: "Never push without asking.", Created: "2026-01-01"}}
	fake := &model.Fake{Response: "Observation[context]: The owner's repos live under a GOPATH-style tree.\nRule[r-0001]: followed\n"}
	evs := []events.Event{ev(events.UserPrompt, "clone it under the import path")}

	withVersion(t, "v1.0.0")
	first, err := mapper(st, fake, rules).MapSession(ctx, "claude", "s1", evs)
	if err != nil {
		t.Fatal(err)
	}
	memA, _ := MemoryRecord(versionNote(), "claude", "laptop-a", "/home/you", nil, now)
	evA := EvidenceRecords(versionItems(), "github", now)
	if n, err := PutMemories(ctx, st, []harness.Memory{versionNote()}, "claude", "laptop-a", "/home/you", nil, now); err != nil || n != 1 {
		t.Fatalf("memories = %d, %v", n, err)
	}
	if n, err := PutEvidence(ctx, st, versionItems(), "github", now); err != nil || n != 1 {
		t.Fatalf("evidence = %d, %v", n, err)
	}

	withVersion(t, "v2.0.0")
	second, err := mapper(st, fake, rules).MapSession(ctx, "claude", "s1", evs)
	if err != nil || second.Ran() || len(fake.Calls) != 1 {
		t.Fatalf("upgrade re-ran the map: calls=%d err=%v", len(fake.Calls), err)
	}
	if second.Observations.Fingerprint != first.Observations.Fingerprint || second.Observations.RecallVersion != "v1.0.0" {
		t.Errorf("observations after upgrade = %+v", second.Observations)
	}
	memB, _ := MemoryRecord(versionNote(), "claude", "laptop-a", "/home/you", nil, now)
	evB := EvidenceRecords(versionItems(), "github", now)
	if memA.Fingerprint != memB.Fingerprint || evA[0].Fingerprint != evB[0].Fingerprint {
		t.Errorf("fingerprints moved with the version: memory %s/%s evidence %s/%s",
			memA.Fingerprint, memB.Fingerprint, evA[0].Fingerprint, evB[0].Fingerprint)
	}
	if n, err := PutMemories(ctx, st, []harness.Memory{versionNote()}, "claude", "laptop-a", "/home/you", nil, now); err != nil || n != 0 {
		t.Errorf("memories after upgrade = %d, %v; want none re-stored", n, err)
	}
	if n, err := PutEvidence(ctx, st, versionItems(), "github", now); err != nil || n != 0 {
		t.Errorf("evidence after upgrade = %d, %v; want none re-stored", n, err)
	}
}

func TestRecordWithoutVersionLoads(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	old := `{"fingerprint":"abc","harness":"claude","session":"s1","model":"haiku","observed_at":"2026-11-01T00:00:00Z","observations":[]}`
	if err := st.PutIfAbsent(ctx, "analysis/claude/s1-abc.json", strings.NewReader(old)); err != nil {
		t.Fatal(err)
	}
	window, err := ListObservations(ctx, st, "claude")
	if err != nil || len(window) != 1 || window[0].RecallVersion != "" || window[0].Fingerprint != "abc" {
		t.Errorf("window = %+v, %v", window, err)
	}
	var run ReduceRecord
	if err := json.Unmarshal([]byte(`{"model":"opus"}`), &run); err != nil || run.RecallVersion != "" {
		t.Errorf("reduce record = %+v, %v", run, err)
	}
	if data, _ := json.Marshal(SessionHits{}); strings.Contains(string(data), "recall_version") {
		t.Errorf("empty version written: %s", data)
	}
}
