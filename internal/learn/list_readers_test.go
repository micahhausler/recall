package learn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/store"
)

// gatedStore holds each Get until readers Gets are in flight, and records
// the most it saw at once.
type gatedStore struct {
	store.Store
	mu       sync.Mutex
	inFlight int
	most     int
	full     chan struct{}
	fail     string
}

func (g *gatedStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	g.mu.Lock()
	g.inFlight++
	g.most = max(g.most, g.inFlight)
	if g.inFlight == readers {
		select {
		case <-g.full:
		default:
			close(g.full)
		}
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.inFlight--
		g.mu.Unlock()
	}()
	select {
	case <-g.full:
	case <-time.After(5 * time.Second):
		return nil, errors.New("fewer than readers Gets ran at once")
	}
	if key == g.fail {
		return nil, errors.New("store down")
	}
	return g.Store.Get(ctx, key)
}

// The window's listings read readers objects at a time, one Get each,
// and keep the listing's order.
func TestListingsReadConcurrently(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMem()
	const n = 5 * readers
	for i := range n {
		so := SessionObservations{Harness: "claude", Host: "laptop-a", Session: fmt.Sprintf("s%02d", i), ObservedAt: "2026-11-18T10:00:00Z"}
		sh := SessionHits{Harness: "claude", Host: "laptop-a", Session: fmt.Sprintf("s%02d", i)}
		for key, v := range map[string]any{fmt.Sprintf("analysis/claude/s%02d.json", i): so, fmt.Sprintf("analysis/hits/claude/s%02d.json", i): sh} {
			data, _ := json.Marshal(v)
			if err := mem.PutIfAbsent(ctx, key, strings.NewReader(string(data))); err != nil {
				t.Fatal(err)
			}
		}
	}
	cs := store.NewCounting(mem)
	g := &gatedStore{Store: cs, full: make(chan struct{})}
	obs, err := ListObservations(ctx, g, "claude")
	if err != nil {
		t.Fatal(err)
	}
	hits, err := ListHits(ctx, g, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != n || len(hits) != n {
		t.Fatalf("read %d observations and %d hits, want %d each", len(obs), len(hits), n)
	}
	for i := range n {
		if want := fmt.Sprintf("s%02d", i); obs[i].Session != want || hits[i].Session != want {
			t.Errorf("record %d: sessions %s and %s, want %s", i, obs[i].Session, hits[i].Session, want)
		}
	}
	if g.most != readers {
		t.Errorf("at most %d Gets at once, want %d", g.most, readers)
	}
	if got := cs.Calls("Get", "analysis/"); got != 2*n {
		t.Errorf("%d Gets, want %d", got, 2*n)
	}
	if got := cs.Calls("List", "analysis/"); got != 2 {
		t.Errorf("%d Lists, want 2", got)
	}

	g = &gatedStore{Store: cs, full: make(chan struct{}), fail: "analysis/claude/s03.json"}
	if _, err := ListObservations(ctx, g, "claude"); err == nil || !strings.Contains(err.Error(), "store down") {
		t.Errorf("a failed observation read: err = %v, want the store's error", err)
	}
	g = &gatedStore{Store: cs, full: make(chan struct{}), fail: "analysis/hits/claude/s03.json"}
	if _, err := ListHits(ctx, g, "claude"); err == nil || !strings.Contains(err.Error(), "store down") {
		t.Errorf("a failed hits read: err = %v, want the store's error", err)
	}
}
