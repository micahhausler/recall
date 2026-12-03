package loop

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/store"
)

// deniedKey refuses writes and reads of one key, like a run policy from an
// older release that grants only learn/reducer.
type deniedKey struct {
	*store.Mem
	key string
}

var errAccessDenied = errors.New("api error AccessDenied: Access Denied")

func (d deniedKey) Put(ctx context.Context, key string, r io.Reader) error {
	if key == d.key {
		return errAccessDenied
	}
	return d.Mem.Put(ctx, key, r)
}

func (d deniedKey) PutIfAbsent(ctx context.Context, key string, r io.Reader) error {
	if key == d.key {
		return errAccessDenied
	}
	return d.Mem.PutIfAbsent(ctx, key, r)
}

func (d deniedKey) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == d.key {
		return nil, errAccessDenied
	}
	return d.Mem.Get(ctx, key)
}

func claimIn(t *testing.T, st store.Store, key string) string {
	t.Helper()
	got, err := readKey(context.Background(), st, key)
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return got
}

// The claim reads under either name, and learn/reducer holds it while both
// exist, since an older release moves the claim by writing only that one.
func TestClaimReadsBothNames(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		objects map[string]string
		want    string
	}{
		"none":         {nil, ""},
		"old name":     {map[string]string{store.ReducerKey: "laptop-b\n"}, "laptop-b"},
		"new name":     {map[string]string{store.ProposerKey: "laptop-c\n"}, "laptop-c"},
		"both, differ": {map[string]string{store.ReducerKey: "laptop-b\n", store.ProposerKey: "laptop-a\n"}, "laptop-b"},
	} {
		st := store.NewMem()
		for k, v := range tc.objects {
			if err := st.Put(ctx, k, strings.NewReader(v)); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := ReadClaim(ctx, st); err != nil || got != tc.want {
			t.Errorf("%s: claim = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

// A claim and a move write both names, and a claim an older release took
// stays put.
func TestClaimWritesBothNames(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	if err := TakeClaim(ctx, st, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	if a, b := claimIn(t, st, store.ReducerKey), claimIn(t, st, store.ProposerKey); a != "laptop-a" || b != "laptop-a" {
		t.Errorf("after claim: %s = %q, %s = %q; want laptop-a in both", store.ReducerKey, a, store.ProposerKey, b)
	}
	if err := MoveClaim(ctx, st, "laptop-b"); err != nil {
		t.Fatal(err)
	}
	if a, b := claimIn(t, st, store.ReducerKey), claimIn(t, st, store.ProposerKey); a != "laptop-b" || b != "laptop-b" {
		t.Errorf("after move: %s = %q, %s = %q; want laptop-b in both", store.ReducerKey, a, store.ProposerKey, b)
	}

	old := store.NewMem()
	if err := old.Put(ctx, store.ReducerKey, strings.NewReader("laptop-b\n")); err != nil {
		t.Fatal(err)
	}
	if err := TakeClaim(ctx, old, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadClaim(ctx, old); got != "laptop-b" {
		t.Errorf("claim over an older release's = %q, want laptop-b", got)
	}
	if got := claimIn(t, old, store.ProposerKey); got != "" {
		t.Errorf("a lost claim wrote %s = %q", store.ProposerKey, got)
	}
}

// A run policy that grants only learn/reducer still claims, moves, and
// reads the claim.
func TestClaimUnderAnOlderRunPolicy(t *testing.T) {
	ctx := context.Background()
	st := deniedKey{Mem: store.NewMem(), key: store.ProposerKey}
	if got, err := ReadClaim(ctx, st); err != nil || got != "" {
		t.Fatalf("unclaimed: %q, %v", got, err)
	}
	if err := TakeClaim(ctx, st, "laptop-a"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := MoveClaim(ctx, st, "laptop-b"); err != nil {
		t.Fatalf("move: %v", err)
	}
	if got, err := ReadClaim(ctx, st); err != nil || got != "laptop-b" {
		t.Errorf("claim = %q, %v; want laptop-b", got, err)
	}
}
