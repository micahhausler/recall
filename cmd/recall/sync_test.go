package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	importsv1 "github.com/micahhausler/recall/api/imports/v1"
	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/evidence"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/imports"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/state"
	"github.com/micahhausler/recall/internal/store"
)

// rejectUploads makes the "rejecttest" store refuse analysis/ writes.
var rejectUploads bool

type rejectStore struct{ store.Store }

func (r rejectStore) PutIfAbsent(ctx context.Context, key string, rd io.Reader) error {
	if rejectUploads && strings.HasPrefix(key, store.AnalysisPrefix) {
		return errors.New("operation error S3: PutObject, api error AccessDenied")
	}
	return r.Store.PutIfAbsent(ctx, key, rd)
}

func init() {
	store.Register("rejecttest", func(context.Context, config.StoreSettings) (store.Store, error) {
		return rejectStore{memRemote}, nil
	})
}

// failingRunner fails the reduce, or every call; safe for observe's
// parallel workers.
type failingRunner struct {
	*scriptedRunner
	reduce, all bool
	mu          sync.Mutex
}

func (r *failingRunner) Run(ctx context.Context, c model.Call, input string) (string, model.Usage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.all || (r.reduce && strings.Contains(input, "# CANDIDATES")) {
		r.calls = append(r.calls, input)
		return "", model.Usage{}, errors.New("model unavailable")
	}
	return r.scriptedRunner.Run(ctx, c, input)
}

const syncChat = "[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ncommand = [\"chat-history\"]\n"

// syncFixture is one machine on the shared memRemote store.
type syncFixture struct {
	*hookFixture
	src *fakeSources
}

// newSyncStore resets the store every syncFixture shares.
func newSyncStore(t *testing.T) {
	t.Helper()
	memRemote, remoteDown, rejectUploads = store.NewMem(), false, false
	t.Cleanup(func() { remoteDown, rejectUploads = false, false })
}

func newSyncFixture(t *testing.T, kind, host, toml string) *syncFixture {
	t.Helper()
	t.Setenv(config.EnvVar, "")
	f := newHookFixtureWith(t, "[learn]\nreview = \"branch\"\n\n"+toml).noOwnerEvidence()
	f.env.settings.Host = host
	if kind != "" {
		f.env.settings.Store.Kind = kind
	}
	src := &fakeSources{fakes: map[string]*imports.Fake{}}
	for name, h := range f.env.settings.Harnesses {
		if h.Import != nil {
			src.fakes[name] = &imports.Fake{Status: importsv1.Status{}}
		}
	}
	return &syncFixture{hookFixture: f, src: src}
}

func claim(t *testing.T, host string) {
	t.Helper()
	if err := loop.TakeClaim(context.Background(), memRemote, host); err != nil {
		t.Fatal(err)
	}
}

func (f *syncFixture) sync(t *testing.T, force bool) (code int, stdout, stderr string) {
	t.Helper()
	stderr = captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			code = runSync(context.Background(), f.env, syncOpts{force: force}, f.src.open)
		})
	})
	return code, stdout, stderr
}

// reduces counts the reduce inputs the runner saw.
func reduces(calls []string) int {
	n := 0
	for _, c := range calls {
		if strings.Contains(c, "# CANDIDATES") {
			n++
		}
	}
	return n
}

func observed(calls []string, text string) bool {
	for _, c := range calls {
		if !strings.Contains(c, "# CANDIDATES") && strings.Contains(c, text) {
			return true
		}
	}
	return false
}

func stampAt(t *testing.T, path string) time.Time {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// monday is a Monday morning in the zone the archive runs in.
var monday = time.Date(2026, 11, 23, 9, 0, 0, 0, time.Local)

func hasKey(t *testing.T, key string) bool {
	t.Helper()
	_, err := memRemote.Head(context.Background(), key)
	return err == nil
}

func lastWeek(now time.Time) archive.Week { return archive.RecentWeeks(1, now)[0] }

func order(t *testing.T, out string, marks ...string) {
	t.Helper()
	at := -1
	for _, m := range marks {
		i := strings.Index(out, m)
		if i < 0 || i < at {
			t.Fatalf("%q is missing or out of order in:\n%s", m, out)
		}
		at = i
	}
}

func TestSyncProposingMachineRunsEveryStepAndAnotherOnlyArchivesAndObserves(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")

	a := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	a.clk.T = monday
	a.transcript(t, "sess-a", monday.AddDate(0, 0, -2))
	code, out, errOut := a.sync(t, false)
	if code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	order(t, out, "import chat:", "archive:", "observe:", "upload:", "apply:")
	if len(a.src.fakes["chat"].Specs) != 1 {
		t.Errorf("imports run = %d, want 1", len(a.src.fakes["chat"].Specs))
	}
	if !hasKey(t, archive.Key("claude", "laptop-a", lastWeek(monday))) {
		t.Error("the week wasn't archived")
	}
	if !observed(a.runner.calls, "always run go vet") || reduces(a.runner.calls) != 1 {
		t.Errorf("observe or propose didn't run: %d calls", len(a.runner.calls))
	}
	if a.pending(t) != 1 || !exists(a.stamp("learn")) {
		t.Error("the proposal wasn't sent or the week not stamped")
	}
	if n := waiting(t, a.hookFixture); n != 0 {
		t.Errorf("%d objects still wait after sync", n)
	}

	b := newSyncFixture(t, "memtest", "laptop-b", syncChat)
	b.clk.T = monday
	b.transcript(t, "sess-b", monday.AddDate(0, 0, -2))
	code, out, errOut = b.sync(t, false)
	if code != 0 {
		t.Fatalf("sync on laptop-b = %d\n%s\n%s", code, out, errOut)
	}
	if n := len(b.src.fakes["chat"].Specs); n != 0 {
		t.Errorf("laptop-b ran the import %d times", n)
	}
	for _, want := range []string{
		"import chat: skipped; laptop-a proposes for this store and runs its imports\n",
		"propose: skipped; laptop-a is the proposing machine for this store\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("laptop-b's sync lacks %q:\n%s", want, out)
		}
	}
	if !hasKey(t, archive.Key("claude", "laptop-b", lastWeek(monday))) {
		t.Error("laptop-b's week wasn't archived")
	}
	if !observed(b.runner.calls, "always run go vet") || reduces(b.runner.calls) != 0 {
		t.Errorf("laptop-b observed %v, reduced %d", observed(b.runner.calls, "go vet"), reduces(b.runner.calls))
	}
	if exists(b.stamp("learn-tried")) {
		t.Error("laptop-b stamped a propose it never ran")
	}

	for _, tc := range []struct {
		f    *syncFixture
		want string
	}{
		{b, "chat: run by laptop-a, skipped here"},
		{a, "chat: last run " + monday.UTC().Format("2006-01-02 15:04") + ", ok"},
	} {
		var sb strings.Builder
		fakeStatusCrontab(t)
		writeStatus(context.Background(), &sb, tc.f.env, statusDeps{
			base: filepath.Join(tc.f.home, ".config", "recall", "config.toml"), scheduler: "cron", self: statusSelf, loc: time.UTC,
			openStore: func(context.Context, *archiveEnv) (store.Store, error) { return memRemote, nil },
		})
		if !strings.Contains(sb.String(), tc.want+"\n") {
			t.Errorf("status on %s lacks %q:\n%s", tc.f.env.settings.Host, tc.want, sb.String())
		}
		if !strings.Contains(sb.String(), "sync:      last run "+monday.UTC().Format("2006-01-02 15:04")) {
			t.Errorf("status on %s lacks the sync line:\n%s", tc.f.env.settings.Host, sb.String())
		}
	}
}

// imported is one session from the Friday before monday.
const imported = `{"session":"s-0001","cwd":"/home/you/src/example","timestamp":"2026-11-20T12:00:00Z","kind":"user_prompt","role":"user","text":"run the imported tests"}
{"session":"s-0001","cwd":"/home/you/src/example","timestamp":"2026-11-20T12:00:04Z","kind":"assistant_text","role":"assistant","text":"done"}
`

// writtenAt dates the stored import session as written at when by the
// fake clock; the store dates it by the real write.
func (f *syncFixture) writtenAt(t *testing.T, when time.Time) {
	t.Helper()
	path := filepath.Join(f.env.settings.Harnesses["chat"].Source, "s-0001.jsonl")
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// An import runs every sync from where the last left off; what it stored
// is observed once quiet, and archived with the week it was written in by
// the first sync after that week ends.
func TestSyncImportsBeforeArchiveAndObserve(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	f.src.fakes["chat"].Files = map[string]string{"one.jsonl": imported}
	f.src.fakes["chat"].Status = importsv1.Status{Sessions: 1}
	f.clk.T = monday

	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	f.writtenAt(t, monday)

	// Past the quiet period, the next sync runs the import again and
	// observes what the first stored.
	f.clk.T = monday.Add(7 * time.Hour)
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("second sync = %d\n%s\n%s", code, out, errOut)
	}
	specs := f.src.fakes["chat"].Specs
	if len(specs) != 2 {
		t.Fatalf("imports run = %d, want 2", len(specs))
	}
	if want := monday.Add(-time.Hour).UTC().Format(time.RFC3339); specs[1].Since != want {
		t.Errorf("second since = %q, want %q", specs[1].Since, want)
	}
	if !observed(f.runner.calls, "run the imported tests") {
		t.Error("the imported session wasn't observed once quiet")
	}

	// Written on Monday, it is in that week's tarball, which the next
	// Monday's sync uploads.
	written := lastWeek(monday.AddDate(0, 0, 7))
	if hasKey(t, archive.Key("chat", "laptop-a", written)) {
		t.Fatal("the week it was written in was archived before it ended")
	}
	f.clk.T = monday.AddDate(0, 0, 7)
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("next week's sync = %d\n%s\n%s", code, out, errOut)
	}
	if key := archive.Key("chat", "laptop-a", written); !hasKey(t, key) {
		t.Errorf("the imported session isn't in the tarball of the week it was written in, %s", key)
	}
}

func TestSyncSkipsImportsOnAnUnclaimedStore(t *testing.T) {
	newSyncStore(t)
	f := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	code, out, errOut := f.sync(t, false)
	if code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	if n := len(f.src.fakes["chat"].Specs); n != 0 {
		t.Errorf("imports run = %d on an unclaimed store", n)
	}
	for _, want := range []string{"import chat: skipped; no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine\n",
		"propose: skipped; no machine proposes for this store yet; `recall init --claim` makes this one the proposing machine\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("sync lacks %q:\n%s", want, out)
		}
	}
}

// `recall import NAME` by hand runs anywhere, and the next sync archives
// what it stored.
func TestHandImportOnAnotherMachineIsArchivedByItsSync(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-b", syncChat)
	f.src.fakes["chat"].Files = map[string]string{"one.jsonl": imported}
	f.src.fakes["chat"].Status = importsv1.Status{Sessions: 1}
	f.clk.T = monday.AddDate(0, 0, -3)
	captureStdout(t, func() {
		if code := runImports(context.Background(), f.env, []string{"chat"}, importFlags{}, f.src.open); code != 0 {
			t.Errorf("import = %d", code)
		}
	})
	if n := len(f.src.fakes["chat"].Specs); n != 1 {
		t.Fatalf("hand import ran %d times", n)
	}
	f.writtenAt(t, monday.AddDate(0, 0, -3))
	f.clk.T = monday
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	if n := len(f.src.fakes["chat"].Specs); n != 1 {
		t.Errorf("the sync on laptop-b ran the import too")
	}
	if !hasKey(t, archive.Key("chat", "laptop-b", lastWeek(f.clk.T))) {
		t.Error("the hand import wasn't archived by the next sync")
	}
}

func TestSyncStepsFailApart(t *testing.T) {
	t.Run("one import fails", func(t *testing.T) {
		newSyncStore(t)
		claim(t, "laptop-a")
		f := newSyncFixture(t, "memtest", "laptop-a", syncChat+"\n[harness.notes]\nformat = \"events\"\n\n[harness.notes.import]\ncommand = [\"notes\"]\n")
		f.src.fakes["chat"].Err = errors.New("exit status 1")
		f.clk.T = monday
		f.transcript(t, "sess", monday.AddDate(0, 0, -2))
		code, out, errOut := f.sync(t, false)
		if code == 0 {
			t.Errorf("sync with a failed import = 0\n%s", out)
		}
		if len(f.src.fakes["notes"].Specs) != 1 {
			t.Error("the other import didn't run")
		}
		if !strings.Contains(errOut, "recall: import chat:") {
			t.Errorf("the failed import wasn't reported:\n%s", errOut)
		}
		if !hasKey(t, archive.Key("claude", "laptop-a", lastWeek(monday))) || !observed(f.runner.calls, "go vet") {
			t.Error("archive or observe didn't run after the failed import")
		}
	})
	t.Run("every model call fails", func(t *testing.T) {
		newSyncStore(t)
		claim(t, "laptop-a")
		f := newSyncFixture(t, "memtest", "laptop-a", "")
		f.env.runner = &failingRunner{scriptedRunner: f.runner, all: true}
		f.clk.T = monday
		f.transcript(t, "sess", monday.AddDate(0, 0, -2))
		code, out, _ := f.sync(t, false)
		if code == 0 {
			t.Errorf("sync with a failing model = 0\n%s", out)
		}
		if !hasKey(t, archive.Key("claude", "laptop-a", lastWeek(monday))) {
			t.Error("the archive didn't upload with the model down")
		}
	})
}

func TestSyncDueRules(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	calls := len(f.runner.calls)
	tried := stampAt(t, f.stamp("learn-tried"))

	f.clk.T = monday.Add(time.Hour)
	code, out, errOut := f.sync(t, false)
	if code != 0 {
		t.Fatalf("second sync = %d\n%s\n%s", code, out, errOut)
	}
	if len(f.runner.calls) != calls {
		t.Errorf("a second sync an hour later made %d model call(s)", len(f.runner.calls)-calls)
	}
	if len(f.src.fakes["chat"].Specs) != 2 {
		t.Error("the second sync didn't run the import")
	}
	for _, want := range []string{"archive: nothing due", "observe: 0 observed", "propose: not due"} {
		if !strings.Contains(out, want) {
			t.Errorf("second sync lacks %q:\n%s", want, out)
		}
	}

	f.clk.T = monday.Add(21 * time.Hour)
	f.sync(t, false)
	if got := stampAt(t, f.stamp("learn-tried")); !got.Equal(tried) {
		t.Error("a sync 21 hours later proposed")
	}
	f.clk.T = monday.Add(22 * time.Hour)
	f.sync(t, false)
	if got := stampAt(t, f.stamp("learn-tried")); !got.Equal(f.clk.T) {
		t.Error("a sync 22 hours later didn't propose")
	}
}

func TestSyncRetriesAFailedProposeADayLater(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	fr := &failingRunner{scriptedRunner: f.runner, reduce: true}
	f.env.runner = fr
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	if code, _, _ := f.sync(t, false); code == 0 {
		t.Error("a failed propose exited 0")
	}
	if got := proposeState(t, f); got.Result != resultFailed || !strings.Contains(got.Detail, "model unavailable") {
		t.Errorf("recorded %+v, want failed with the reason", got)
	}
	if reduces(f.runner.calls) != 1 || exists(f.stamp("learn")) {
		t.Fatal("the failing propose didn't run once, or was stamped done")
	}
	f.clk.T = monday.Add(time.Hour)
	f.sync(t, false)
	if reduces(f.runner.calls) != 1 {
		t.Error("a sync an hour later retried the failed propose")
	}
	fr.reduce = false
	f.clk.T = monday.Add(25 * time.Hour)
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync a day later = %d\n%s\n%s", code, out, errOut)
	}
	if reduces(f.runner.calls) != 2 || f.pending(t) != 1 {
		t.Error("a sync a day later didn't retry the propose")
	}
}

// placingRunner proposes a rule and a skill on every reduce with a
// candidate, however often they were proposed before.
type placingRunner struct{ reduces int }

func (r *placingRunner) Run(_ context.Context, _ model.Call, input string) (string, model.Usage, error) {
	if !strings.Contains(input, "# CANDIDATES") {
		if strings.Contains(input, "force push") {
			return "Observation[correction]: Ask the owner before any force push.\n", model.Usage{}, nil
		}
		return "Observation[correction]: Run go vet before saying a change is done.\n", model.Usage{}, nil
	}
	r.reduces++
	if !strings.Contains(input, "Candidate[") {
		return "## Proposals\n\n(none)\n", model.Usage{}, nil
	}
	ids := map[bool]string{} // keyed by whether it is the skill's
	for _, l := range strings.Split(input, "\n") {
		if i := strings.Index(l, "Candidate["); i >= 0 {
			id, _, _ := strings.Cut(l[i+len("Candidate["):], "]")
			ids[strings.Contains(l, "force push")] = id
		}
	}
	return "## Proposals\n\n### add: Run go vet before done\n- target: ~/.claude/CLAUDE.md\n" +
		"- rule: Run go vet before saying a change is done.\n- evidence: " + ids[false] + "\n\n" +
		"### skill: Ask before a force push\n- name: ask-push\n- rule: Ask first.\n- evidence: " + ids[true] + "\n", model.Usage{}, nil
}

// placingEditor makes both of placingRunner's edits.
func placingEditor(input string, _ []string) (string, error) {
	var out []string
	for _, l := range strings.Split(input, "\n") {
		p, ok := strings.CutPrefix(l, "- edit: ")
		if !ok {
			continue
		}
		line := "Applied[add]: Run go vet before done -- " + p
		if filepath.Base(p) == "SKILL.md" {
			line = "Applied[skill]: Ask before a force push -- " + p
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, []byte("# Rules\n\n- Run go vet before saying a change is done.\n"), 0o644); err != nil {
			return "", err
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n"), nil
}

func proposeState(t *testing.T, f *syncFixture) syncStep {
	t.Helper()
	st, ok := loadSyncState(config.SyncStatePath(f.home))
	if !ok {
		t.Fatal("no sync state")
	}
	return st.Steps[len(st.Steps)-1]
}

// A proposal no git checkout can take is held, not failed: the rest
// publishes, the sync exits 0, and later syncs try again without staging
// the published one twice.
func TestSyncHoldsAProposalWithNoCheckout(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.env.settings.Learn.Skills = filepath.Join(f.home, "skills")
	runner := &placingRunner{}
	f.env.runner = runner
	f.editor.Apply = placingEditor
	dot := filepath.Join(f.home, ".claude")
	branches := func(dir string) string {
		return gitIn(t, dir, "branch", "--format=%(refname:short)", "--list", "learn-*")
	}

	f.clk.T = monday
	f.transcript(t, "sess-vet", monday.AddDate(0, 0, -2))
	promptTranscript(t, f.hookFixture, "sess-push", "ask me before any force push", monday.AddDate(0, 0, -2))
	held := func(when string) {
		t.Helper()
		code, out, errOut := f.sync(t, false)
		if code != 0 {
			t.Fatalf("%s: sync = %d\n%s\n%s", when, code, out, errOut)
		}
		const detail = "1 proposal held back: no git checkout holds ~/skills/ask-push/SKILL.md"
		if !strings.Contains(out, "apply: "+detail) || !strings.Contains(out, "propose: held; ") {
			t.Errorf("%s: the output doesn't say what was held:\n%s", when, out)
		}
		if got := proposeState(t, f); got.Result != resultHeld || !strings.HasPrefix(got.Detail, detail) {
			t.Errorf("%s: recorded %+v, want held", when, got)
		}
		if exists(f.stamp("learn")) || !stampAt(t, f.stamp("learn-tried")).Equal(f.clk.T) {
			t.Errorf("%s: a held propose was stamped done, or not stamped tried", when)
		}
		if got := branches(dot); f.pending(t) != 1 || got != "learn-laptop-a-"+monday.Format("2006-01-02") {
			t.Errorf("%s: %d pending on branches %q, want the rule's alone", when, f.pending(t), got)
		}
	}
	held("first sync")

	f.clk.T = monday.Add(time.Hour)
	if _, out, _ := f.sync(t, false); runner.reduces != 1 || !strings.Contains(out, "propose: not due") {
		t.Errorf("a sync an hour later proposed again:\n%s", out)
	}
	f.clk.T = monday.Add(25 * time.Hour)
	held("a day later")

	// With the skills directory in a checkout, a forced sync the same day
	// sends the held one alone.
	skills := f.env.settings.Learn.Skills
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, skills, "init", "-q")
	gitIn(t, skills, "commit", "-q", "--allow-empty", "-m", "seed")
	f.clk.T = monday.Add(26 * time.Hour)
	if code, out, errOut := f.sync(t, true); code != 0 {
		t.Fatalf("sync after the fix = %d\n%s\n%s", code, out, errOut)
	}
	if got := proposeState(t, f); got.Result != resultOK || !exists(f.stamp("learn")) {
		t.Errorf("after the fix: recorded %+v, want ok and stamped", got)
	}
	if a, b := branches(dot), branches(skills); f.pending(t) != 2 || strings.Contains(a, "\n") || b == "" {
		t.Errorf("after the fix: %d pending, branches %q and %q", f.pending(t), a, b)
	}
}

// A target the owner keeps out of its repo is held the same way.
func TestSyncHoldsAnUntrackedTarget(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	dot := filepath.Join(f.home, ".claude")
	gitIn(t, dot, "rm", "-q", "--cached", "CLAUDE.md")
	gitIn(t, dot, "commit", "-q", "-m", "keep it here")
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	code, out, errOut := f.sync(t, false)
	if code != 0 || f.pending(t) != 0 || gitIn(t, dot, "branch", "--list", "learn-*") != "" {
		t.Fatalf("sync = %d, %d pending\n%s\n%s", code, f.pending(t), out, errOut)
	}
	const detail = "1 proposal held back: git doesn't track ~/.claude/CLAUDE.md"
	if got := proposeState(t, f); got.Result != resultHeld || !strings.HasPrefix(got.Detail, detail) || !strings.Contains(out, detail) {
		t.Errorf("recorded %+v, want held; printed\n%s", got, out)
	}
}

// A target in a dotfiles repo at ~ with no ~/.git goes out for review
// through review.repos. Without the entry the proposal is held and the
// review it already has stays pending, and neither fails the sync.
func TestSyncProposesToASeparateGitDir(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	dir := filepath.Join(f.home, ".dotfiles")
	if err := os.RemoveAll(filepath.Join(f.home, ".claude", ".git")); err != nil {
		t.Fatal(err)
	}
	dotfilesAt(t, f.home, dir)
	dotfiles := func(args ...string) string {
		return gitIn(t, f.home, append([]string{"--git-dir", dir, "--work-tree", f.home}, args...)...)
	}
	dotfiles("add", ".claude/CLAUDE.md")
	dotfiles("commit", "-q", "-m", "rules")
	repos := map[string]config.ReviewRepo{"dotfiles": {Path: f.home, GitDir: dir}}

	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	if code, out, errOut := f.sync(t, false); code != 0 || proposeState(t, f).Result != resultHeld {
		t.Fatalf("with no entry: sync = %d, %+v\n%s\n%s", code, proposeState(t, f), out, errOut)
	}
	f.env.settings.Review.Repos = repos
	f.clk.T = monday.Add(23 * time.Hour)
	if code, out, errOut := f.sync(t, false); code != 0 || proposeState(t, f).Result != resultOK || f.pending(t) != 1 {
		t.Fatalf("with the entry: sync = %d, %d pending\n%s\n%s", code, f.pending(t), out, errOut)
	}
	branch := "learn-laptop-a-" + f.clk.T.Format("2006-01-02")
	if got := dotfiles("diff", "--name-only", "HEAD", branch); got != ".claude/CLAUDE.md" {
		t.Errorf("%s changes %q", branch, got)
	}

	f.env.settings.Review.Repos = nil
	f.clk.T = monday.Add(46 * time.Hour)
	code, out, errOut := f.sync(t, false)
	if code != 0 || f.pending(t) != 1 {
		t.Errorf("with the entry gone: sync = %d, %d pending\n%s\n%s", code, f.pending(t), out, errOut)
	}
	if !strings.Contains(errOut, "restore the checkout, or its review.repos entry") {
		t.Errorf("the unreadable repo went unreported:\n%s", errOut)
	}

	// The real publisher reads the merge through the entry.
	f.env.settings.Review.Repos = repos
	dotfiles("merge", "-q", branch)
	f.clk.T = monday.Add(69 * time.Hour)
	if code, out, errOut := f.sync(t, false); code != 0 || f.pending(t) != 0 || !strings.Contains(out, "proposals: 1 decided") {
		t.Errorf("after the merge: sync = %d, %d pending\n%s\n%s", code, f.pending(t), out, errOut)
	}
}

func TestSyncCarriesTheHookStampOver(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	if err := state.Touch(f.stamp("learn"), monday.Add(-21*time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	f.sync(t, false)
	if reduces(f.runner.calls) != 0 || exists(f.stamp("learn-tried")) {
		t.Error("a machine whose hook proposed 21 hours ago proposed again")
	}
}

func TestSyncProposesOnceTheGapHasPassed(t *testing.T) {
	for _, tc := range []struct {
		name string
		last time.Duration
		want bool
	}{
		{"a minute short of 22 hours", -22*time.Hour + time.Minute, false},
		{"22 hours", -22 * time.Hour, true},
		{"a minute short of a day", -24*time.Hour + time.Minute, true},
		{"six days", -6 * 24 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newSyncStore(t)
			claim(t, "laptop-a")
			f := newSyncFixture(t, "memtest", "laptop-a", "")
			f.clk.T = monday
			if err := state.Touch(f.stamp("learn"), monday.Add(tc.last)); err != nil {
				t.Fatal(err)
			}
			f.transcript(t, "sess", monday.AddDate(0, 0, -2))
			f.sync(t, false)
			if got := exists(f.stamp("learn-tried")); got != tc.want {
				t.Errorf("proposed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSyncForce(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	a := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	a.clk.T = monday
	a.transcript(t, "sess", monday.AddDate(0, 0, -2))
	a.sync(t, false)
	a.clk.T = monday.Add(time.Hour)
	a.transcript(t, "sess-new", monday.Add(30*time.Minute))
	if code, out, errOut := a.sync(t, true); code != 0 {
		t.Fatalf("sync --force = %d\n%s\n%s", code, out, errOut)
	}
	if !stampAt(t, a.stamp("learn-tried")).Equal(a.clk.T) {
		t.Error("--force didn't propose inside the week")
	}
	if n := len(a.runner.calls); n < 3 {
		t.Errorf("--force made %d model calls; want the active session observed and a propose", n)
	}

	b := newSyncFixture(t, "memtest", "laptop-b", syncChat)
	b.clk.T = monday
	b.sync(t, true)
	if reduces(b.runner.calls) != 0 || len(b.src.fakes["chat"].Specs) != 0 {
		t.Error("--force proposed or imported off the proposing machine")
	}
}

// F4: a Monday sync uploads the week before and observes its sessions.
func TestSyncMondayArchivesAndObservesTheWeekBefore(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	sat := time.Date(2026, 11, 21, 15, 0, 0, 0, time.Local)
	f.transcript(t, "sess-f4", sat)
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	week := lastWeek(monday)
	if week.String() != "2026-W47" {
		t.Fatalf("the week before Monday 2026-11-23 is %s", week)
	}
	rc, err := memRemote.Get(context.Background(), archive.Key("claude", "laptop-a", week))
	if err != nil {
		t.Fatalf("this sync uploaded no %s tarball: %v", week, err)
	}
	defer rc.Close()
	var claude harness.Harness
	for _, h := range f.env.harnesses {
		if h.Name() == "claude" {
			claude = h
		}
	}
	evs, err := harness.ReadTarZstFrom(claude, rc, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		found = found || e.Session == "sess-f4"
	}
	if !found {
		t.Error("the tarball lacks the Saturday session")
	}
	if !observed(f.runner.calls, "always run go vet") {
		t.Error("the same sync didn't observe the Saturday session")
	}
}

func TestSyncWaitsOutTheQuietPeriod(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	f.transcript(t, "sess", monday.Add(-time.Hour))
	f.sync(t, false)
	if observed(f.runner.calls, "go vet") {
		t.Error("a session active an hour ago was observed")
	}
	f.clk.T = monday.Add(6 * time.Hour)
	f.sync(t, false)
	if !observed(f.runner.calls, "go vet") {
		t.Error("a later sync didn't observe the session once it was quiet")
	}
}

func TestSyncHeldLockRunsNothing(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	release, ok := state.Lock(filepath.Join(hookStateDir(f.env), "hook.lock"), workerStale, monday)
	if !ok {
		t.Fatal("lock")
	}
	defer release()
	code, _, errOut := f.sync(t, false)
	if code == 0 || !strings.Contains(errOut, "nothing ran") {
		t.Errorf("sync under a held lock = %d: %s", code, errOut)
	}
	if len(f.runner.calls) != 0 || len(f.src.fakes["chat"].Specs) != 0 || hasKey(t, archive.Key("claude", "laptop-a", lastWeek(monday))) {
		t.Error("sync ran a step under a held lock")
	}
}

// The first sync reaches back over the transcripts on disk, bounded by the
// window init prints, so the first proposal comes from the first sync.
func TestSyncFirstRunObservesTheWindow(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	f.transcript(t, "sess-recent", monday.AddDate(0, 0, -5))
	promptTranscript(t, f.hookFixture, "sess-old", "ask me before any force push", monday.AddDate(0, 0, -mapWindowDays-2))
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	if !observed(f.runner.calls, "always run go vet") {
		t.Error("the first sync didn't observe a session 5 days old")
	}
	if observed(f.runner.calls, "force push") {
		t.Error("the first sync observed a session older than the window")
	}
	if got := f.pending(t); got != 1 {
		t.Errorf("pending reviews after the first sync = %d, want 1", got)
	}
}

// A propose with no candidates to read isn't a settled run, so the first
// sessions to arrive are proposed by a sync a day later.
func TestSyncProposeWaitsForCandidates(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	f.sync(t, false)
	if exists(f.stamp("learn")) {
		t.Error("a propose over nothing was stamped as a settled run")
	}
	if !exists(f.stamp("learn-tried")) {
		t.Error("the empty propose wasn't marked as tried")
	}
	f.clk.T = monday.Add(25 * time.Hour)
	f.transcript(t, "sess-new", f.clk.T.Add(-7*time.Hour))
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync a day later = %d\n%s\n%s", code, out, errOut)
	}
	if got := f.pending(t); got != 1 {
		t.Errorf("pending reviews a day later = %d, want 1", got)
	}
	if !exists(f.stamp("learn")) {
		t.Error("the propose that read candidates wasn't stamped")
	}
}

// Each sync scans each evidence source once; no daily gate holds a scan back.
func TestSyncScansEvidenceEachRun(t *testing.T) {
	src := &evidence.Fake{}
	t.Cleanup(evidence.Register("fake", func(o evidence.Options) (evidence.Source, error) { return src, nil }))
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.env.settings.Learn.Evidence = []string{"fake"}
	f.clk.T = monday
	f.sync(t, false)
	if got := len(src.Since); got != 1 {
		t.Fatalf("evidence scans after the first sync = %d, want 1", got)
	}
	f.clk.T = monday.Add(2 * time.Hour)
	f.sync(t, false)
	if got := len(src.Since); got != 2 {
		t.Errorf("evidence scans after a second sync the same day = %d, want 2", got)
	}
}

func TestSyncUploadsWhatAHandObserveLeft(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	observeOnce(t, f.hookFixture)
	if waiting(t, f.hookFixture) == 0 {
		t.Fatal("nothing waits after a hand observe")
	}
	var code int
	errOut := captureStderr(t, func() {
		captureStdout(t, func() {
			code, _ = learnRun(context.Background(), f.env, f.runner, "", loop.Window{}, false)
		})
	})
	if code == 0 || !strings.Contains(errOut, "run `recall sync`") {
		t.Errorf("a hand propose with observations waiting = %d: %s", code, errOut)
	}
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	if waiting(t, f.hookFixture) != 0 {
		t.Error("observations still wait after sync")
	}
	if keys, _ := memRemote.List(context.Background(), "analysis/"); len(keys) == 0 {
		t.Error("the store has no observations after sync")
	}
	if f.pending(t) != 1 {
		t.Error("propose didn't run once the observations were uploaded")
	}
}

func TestSyncStopsProposeWhenTheUploadFails(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	rejectUploads = true
	f := newSyncFixture(t, "rejecttest", "laptop-a", "")
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	code, out, errOut := f.sync(t, false)
	if code == 0 {
		t.Errorf("sync with a rejected upload = 0\n%s", out)
	}
	if !strings.Contains(errOut, "recall: upload:") || !strings.Contains(out, "propose: not run;") {
		t.Errorf("the upload failure or the stopped propose wasn't reported:\n%s\n%s", out, errOut)
	}
	if exists(f.stamp("learn")) || exists(f.stamp("learn-tried")) || reduces(f.runner.calls) != 0 {
		t.Error("propose ran or was stamped after the upload failed")
	}

	rejectUploads = false
	f.clk.T = monday.Add(time.Hour)
	if code, out, errOut := f.sync(t, false); code != 0 {
		t.Fatalf("sync with the remote back = %d\n%s\n%s", code, out, errOut)
	}
	if waiting(t, f.hookFixture) != 0 || f.pending(t) != 1 {
		t.Error("the next sync didn't upload and propose")
	}
}

// On an fs store with no proposals, sync exits 0 and says one line per step.
func TestSyncFSStoreOneLinePerStep(t *testing.T) {
	f := newSyncFixture(t, "", "laptop-a", "")
	code, out, errOut := f.sync(t, false)
	if code != 0 {
		t.Fatalf("sync = %d\n%s\n%s", code, out, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var steps []string
	for _, l := range lines {
		steps = append(steps, strings.SplitN(l, ":", 2)[0])
	}
	if got := strings.Join(steps, ","); got != "import,archive,observe,propose" {
		t.Errorf("sync's lines are %q:\n%s", got, out)
	}
	if len(f.runner.calls) != 0 {
		t.Errorf("sync with nothing to do made %d model call(s)", len(f.runner.calls))
	}
}

// A store whose reads fail can't say who proposes, so imports and propose
// are skipped, and recorded as skipped, not failed.
func TestSyncSkipsImportsAndProposeWhenTheClaimIsUnreadable(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	remoteDown = true
	f := newSyncFixture(t, "memtest", "laptop-a", syncChat)
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	_, out, _ := f.sync(t, false)
	if n := len(f.src.fakes["chat"].Specs); n != 0 || reduces(f.runner.calls) != 0 {
		t.Errorf("with the claim unreadable: %d import(s), %d reduce(s)", n, reduces(f.runner.calls))
	}
	for _, want := range []string{"import chat: skipped; couldn't read which machine proposes", "propose: skipped; couldn't read which machine proposes"} {
		if !strings.Contains(out, want) {
			t.Errorf("sync lacks %q:\n%s", want, out)
		}
	}
	st, ok := loadSyncState(config.SyncStatePath(f.home))
	if !ok {
		t.Fatal("no sync state")
	}
	for _, step := range st.Steps {
		if (step.Step == "import chat" || step.Step == "propose") && step.Result != resultSkipped {
			t.Errorf("%s = %s, want skipped", step.Step, step.Result)
		}
	}
	if exists(f.stamp("learn-tried")) {
		t.Error("a propose was tried with the claim unreadable")
	}
}

// The upload needs no model, so a runner that won't open still uploads.
func TestSyncUploadsWithNoRunner(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	observeOnce(t, f.hookFixture)
	if waiting(t, f.hookFixture) == 0 {
		t.Fatal("nothing waits after a hand observe")
	}
	f.env.runner = nil
	f.env.settings.Learn.Runner = "no-such-runner"
	code, out, errOut := f.sync(t, false)
	if code == 0 {
		t.Errorf("sync with no runner = 0\n%s", out)
	}
	if n := waiting(t, f.hookFixture); n != 0 || !strings.Contains(out, "upload: ") {
		t.Errorf("%d objects still wait with no runner:\n%s\n%s", n, out, errOut)
	}
}

// A propose whose stamps can't be written still succeeds, and says the
// next sync may propose again instead of failing silently.
func TestSyncWarnsWhenAProposeStampCantBeWritten(t *testing.T) {
	newSyncStore(t)
	claim(t, "laptop-a")
	f := newSyncFixture(t, "memtest", "laptop-a", "")
	f.clk.T = monday
	for _, s := range []string{f.stamp("learn"), f.stamp("learn-tried")} {
		if err := os.MkdirAll(filepath.Join(s, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		old := monday.AddDate(0, 0, -8)
		if err := os.Chtimes(s, old, old); err != nil {
			t.Fatal(err)
		}
	}
	f.transcript(t, "sess", monday.AddDate(0, 0, -2))
	code, out, errOut := f.sync(t, false)
	if code != 0 || reduces(f.runner.calls) != 1 {
		t.Fatalf("sync = %d, %d reduces\n%s\n%s", code, reduces(f.runner.calls), out, errOut)
	}
	for _, want := range []string{"recall: propose: recording this try: ", "recall: propose: recording this run: "} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
}
