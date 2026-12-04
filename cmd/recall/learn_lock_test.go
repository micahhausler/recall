package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/state"
	"github.com/micahhausler/recall/internal/store"
)

// holdLock takes the state lock the way a running sync does.
func holdLock(t *testing.T, f *hookFixture) {
	t.Helper()
	release, ok := state.Lock(loop.LockPath(f.home), loop.LockStale, f.clk.T)
	if !ok {
		t.Fatal("couldn't take the state lock")
	}
	t.Cleanup(release)
}

// Every ledger writer refuses while a sync holds the lock, and leaves the
// ledger as it was; a caller that holds the lock runs.
func TestLedgerWritersRefuseWhileLocked(t *testing.T) {
	f := newHookFixture(t).noOwnerEvidence()
	runner := lessonRunner{}
	f.env.runner = runner
	ctx := context.Background()
	f.transcript(t, "sess-vet", f.clk.T.Add(-8*time.Hour))
	if code := learnMap(ctx, f.env, runner, "30d", 0, false, false, 0); code != 0 {
		t.Fatalf("learn map = %d", code)
	}
	if code, done := learnRun(ctx, f.env, runner, "", loop.Window{}, false); code != 0 || !done {
		t.Fatalf("learn run = %d, done %v", code, done)
	}
	dir, err := loop.LatestRun(learnStateRoot(f.env))
	if err != nil {
		t.Fatal(err)
	}
	path := config.LedgerPath(f.home)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	holdLock(t, f)
	f.clk.T = f.clk.T.Add(time.Minute)
	steps := map[string]func(*loop.Env) error{
		"rules sync": func(e *loop.Env) error { return loop.RulesSync(ctx, e) },
		"reduce": func(e *loop.Env) error {
			_, err := loop.Reduce(ctx, e, loop.ReduceOptions{Runner: runner})
			return err
		},
		"apply": func(e *loop.Env) error {
			_, err := loop.Apply(ctx, e, dir, false)
			return err
		},
		"run": func(e *loop.Env) error {
			_, err := loop.Run(ctx, e, loop.ReduceOptions{Runner: runner})
			return err
		},
	}
	for name, step := range steps {
		if err := step(f.env.loop()); !errors.Is(err, loop.ErrLocked) {
			t.Errorf("%s: err = %v, want ErrLocked", name, err)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Errorf("%s changed the ledger while locked", name)
		}
	}
	commands := map[string]func() int{
		"learn rules sync": func() int { return learnRulesSync(ctx, f.env) },
		"learn reduce":     func() int { return learnReduce(ctx, f.env, runner, "", false, loop.Window{}, false) },
		"learn apply":      func() int { code, _ := applyRun(ctx, f.env, dir, false); return code },
		"propose":          func() int { code, _ := learnRun(ctx, f.env, runner, "", loop.Window{}, false); return code },
	}
	for name, cmd := range commands {
		var code int
		stderr := captureStderr(t, func() { code = cmd() })
		if want := "recall: another recall run holds ~/.local/state/recall/hook.lock; try again when it finishes\n"; code != 2 || stderr != want {
			t.Errorf("%s = %d, stderr %q; want 2, %q", name, code, stderr, want)
		}
	}
	if _, err := loop.Reduce(ctx, f.env.loop(), loop.ReduceOptions{Runner: runner, DryRun: true}); err != nil {
		t.Errorf("a dry-run reduce took the lock: %v", err)
	}
	if _, err := loop.Apply(ctx, f.env.loop(), dir, true); err != nil {
		t.Errorf("a dry-run apply took the lock: %v", err)
	}
	if code := localRulesSync(ctx, f.env); code != 0 {
		t.Errorf("init's local rules sync = %d, want 0 with a note", code)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("a dry run or init's rules sync changed the ledger while locked")
	}
	if code, _ := learnRun(ctx, f.env.holding(), runner, "", loop.Window{}, false); code != 0 {
		t.Errorf("learn run holding the lock = %d", code)
	}
}

// While a sync holds the lock, proposals lists this machine's copy and says so.
func TestReviewsWhileLockedListsLocalCopy(t *testing.T) {
	f := newHookFixture(t).noOwnerEvidence()
	runner := lessonRunner{}
	f.env.runner = runner
	ctx := context.Background()
	f.transcript(t, "sess-vet", f.clk.T.Add(-8*time.Hour))
	if code := learnMap(ctx, f.env, runner, "30d", 0, false, false, 0); code != 0 {
		t.Fatalf("learn map = %d", code)
	}
	if code, done := learnRun(ctx, f.env, runner, "", loop.Window{}, false); code != 0 || !done {
		t.Fatalf("learn run = %d, done %v", code, done)
	}
	path := config.LedgerPath(f.home)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	holdLock(t, f)
	e := f.env.loop()
	var got []loop.Event
	e.Report = func(ev loop.Event) { got = append(got, ev) }
	reviews, err := loop.Reviews(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 1 {
		t.Errorf("reviews = %d, want 1", len(reviews))
	}
	if len(got) != 1 || got[0] != (loop.ReviewsNotRefreshed{Lock: loop.LockPath(f.home)}) {
		t.Errorf("events = %#v, want ReviewsNotRefreshed", got)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("reviews changed the ledger while locked")
	}
}

// countHarness counts what a run asks of a harness.
type countHarness struct {
	harness.Harness
	c *calls
}

type calls struct {
	mu          sync.Mutex
	inventories int
	sessions    int
	reads       map[string]int
}

func (h countHarness) Inventory(ctx context.Context, dir string) (harness.Inventory, error) {
	h.c.mu.Lock()
	h.c.inventories++
	h.c.mu.Unlock()
	return h.Harness.Inventory(ctx, dir)
}

func (h countHarness) Sessions() ([]harness.SessionFile, error) {
	h.c.mu.Lock()
	h.c.sessions++
	h.c.mu.Unlock()
	return h.Harness.Sessions()
}

func (h countHarness) ReadSessionFile(path, host string) ([]events.Event, error) {
	h.c.mu.Lock()
	h.c.reads[path]++
	h.c.mu.Unlock()
	return h.Harness.ReadSessionFile(path, host)
}

// countStore counts claim reads and observation listings.
type countStore struct {
	store.Store
	mu    *sync.Mutex
	gets  map[string]int
	lists map[string]int
}

func (s countStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	s.gets[key]++
	s.mu.Unlock()
	return s.Store.Get(ctx, key)
}

func (s countStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists[prefix]++
	s.mu.Unlock()
	return s.Store.List(ctx, prefix)
}

// reduceSpy notes how many claim reads came before the reduce's model call.
type reduceSpy struct {
	model.Runner
	st       countStore
	atReduce *int
}

func (r reduceSpy) Run(ctx context.Context, call model.Call, input string) (string, model.Usage, error) {
	if strings.Contains(input, "# CANDIDATES") && *r.atReduce < 0 {
		r.st.mu.Lock()
		*r.atReduce = r.st.gets[store.ReducerKey]
		r.st.mu.Unlock()
	}
	return r.Runner.Run(ctx, call, input)
}

// One run reads the repos, taken names, claim, and observations once.
func TestRunReadsItsInputsOnce(t *testing.T) {
	f := newHookFixture(t).noOwnerEvidence()
	c := &calls{reads: map[string]int{}}
	for i, h := range f.env.harnesses {
		f.env.harnesses[i] = countHarness{h, c}
	}
	st := countStore{mu: &sync.Mutex{}, gets: map[string]int{}, lists: map[string]int{}}
	old := storeOpen
	t.Cleanup(func() { storeOpen = old })
	storeOpen = func(ctx context.Context, s config.StoreSettings) (store.Store, error) {
		inner, err := store.Open(ctx, s)
		if err != nil {
			return nil, err
		}
		return countStore{inner, st.mu, st.gets, st.lists}, nil
	}
	ctx := context.Background()
	f.transcript(t, "sess-vet", f.clk.T.Add(-8*time.Hour))
	if code := learnMap(ctx, f.env, lessonRunner{}, "30d", 0, false, false, 0); code != 0 {
		t.Fatalf("learn map = %d", code)
	}
	if claimSt, _, err := openStore(ctx, f.env); err != nil || loop.TakeClaim(ctx, claimSt, f.env.settings.Host) != nil {
		t.Fatal("couldn't claim the store")
	}
	*c = calls{reads: map[string]int{}}
	clear(st.gets)
	clear(st.lists)
	atReduce := -1
	runner := reduceSpy{Runner: lessonRunner{}, st: st, atReduce: &atReduce}
	f.env.runner = runner
	if code, done := learnRun(ctx, f.env, runner, "", loop.Window{}, false); code != 0 || !done {
		t.Fatalf("learn run = %d, done %v", code, done)
	}
	if c.inventories != 1 {
		t.Errorf("inventories = %d, want 1", c.inventories)
	}
	if len(c.reads) == 0 {
		t.Error("no session was read for taken names")
	}
	for path, n := range c.reads {
		if n != 1 {
			t.Errorf("%s read %d times, want 1", path, n)
		}
	}
	if atReduce != 1 {
		t.Errorf("claim reads before the reduce call = %d, want 1", atReduce)
	}
	if st.gets[store.ReducerKey] <= atReduce {
		t.Error("the publish trusted the claim read before the model call")
	}
	if n := st.lists["analysis/claude/"]; n != 1 {
		t.Errorf("observation listings = %d, want 1", n)
	}
}
