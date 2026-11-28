package learn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
)

// plantedToken is GitHub-shaped, built at runtime so no source line holds one.
func plantedToken() string { return "ghp_" + strings.Repeat("A1b2C3", 6) }

const redactedToken = "[REDACTED:github-token]"

// secretSession holds the token in an owner prompt, assistant text, and a
// failed tool result.
func secretSession(tok string) []events.Event {
	return []events.Event{
		ev(events.UserPrompt, "push with "+tok+" as the token"),
		ev(events.AssistantText, "Pushing with "+tok+" now."),
		{Kind: events.ToolResult, Tool: "Bash", Input: "git push", OK: events.Bool(false), Text: "remote rejected " + tok},
		ev(events.UserPrompt, "no, never paste "+tok+" into a command"),
	}
}

var redactRules = []Rule{{ID: "r-0001", Text: "Never paste a token.", TextHash: textHash("Never paste a token.")}}

func TestMapInputRedactedWhenOn(t *testing.T) {
	tok := plantedToken()
	evs := secretSession(tok)
	for _, on := range []bool{true, false} {
		fake := &model.Fake{Response: "NONE\n"}
		m := mapper(store.NewMem(), fake, redactRules)
		m.Redact = on
		if _, err := m.MapSession(context.Background(), "claude", "s1", evs); err != nil {
			t.Fatal(err)
		}
		if len(fake.Calls) != 1 {
			t.Fatalf("redact=%v: calls = %d", on, len(fake.Calls))
		}
		in := fake.Calls[0].Input
		if !strings.HasPrefix(in, mapPrompt) || !strings.Contains(in, "Rule[r-0001]: Never paste a token.") {
			t.Errorf("redact=%v: prompt or rule text changed:\n%s", on, in)
		}
		if on {
			if strings.Contains(in, tok) || strings.Count(in, redactedToken) != 4 {
				t.Errorf("redact on: session not redacted:\n%s", in)
			}
			continue
		}
		want := mapPrompt + "\n\n" + hitsPrompt + "\n\n# SESSION\n\n" + Render(evs) +
			"\n\n# CURRENT RULES\n\nRule[r-0001]: Never paste a token.\n"
		if in != want {
			t.Errorf("redact off: input differs from the unredacted input:\n%s", in)
		}
	}
}

// A quote the model takes from the redacted session still counts as
// owner-typed.
func TestRedactedQuoteIsOwnerTyped(t *testing.T) {
	fake := &model.Fake{Response: "Quote: \"never paste " + redactedToken + " into a command\"\nObservation[correction]: Tokens stay out of commands.\n"}
	m := mapper(store.NewMem(), fake, nil)
	m.Redact = true
	res, err := m.MapSession(context.Background(), "claude", "s1", secretSession(plantedToken()))
	if err != nil {
		t.Fatal(err)
	}
	o := res.Observations.Observations
	if len(o) != 1 || o[0].Source != SourceOwner || !strings.Contains(o[0].Quote, redactedToken) {
		t.Errorf("observations = %+v", o)
	}
}

// The store keys don't depend on the key, and a pass with the key flipped
// reads the cache.
func TestRedactKeepsCacheKeys(t *testing.T) {
	ctx := context.Background()
	evs := secretSession(plantedToken())
	keys := func(on bool) []string {
		st := store.NewMem()
		m := mapper(st, &model.Fake{Response: "Rule[r-0001]: violated\n"}, redactRules)
		m.Redact = on
		if _, err := m.MapSession(ctx, "claude", "s1", evs); err != nil {
			t.Fatal(err)
		}
		ks, err := st.List(ctx, "analysis/")
		if err != nil {
			t.Fatal(err)
		}
		return ks
	}
	on, off := keys(true), keys(false)
	if len(on) != 2 || !slices.Equal(on, off) {
		t.Errorf("keys with redaction %v, without %v", on, off)
	}
	if want := Key("claude", "s1", Fingerprint(Render(evs), model.Call{Model: "haiku"})); !slices.Contains(on, want) {
		t.Errorf("keys %v miss %s", on, want)
	}

	for _, first := range []bool{true, false} {
		st := store.NewMem()
		fake := &model.Fake{Response: "Rule[r-0001]: violated\n"}
		m := mapper(st, fake, redactRules)
		m.Redact = first
		if _, err := m.MapSession(ctx, "claude", "s1", evs); err != nil {
			t.Fatal(err)
		}
		m.Redact = !first
		res, err := m.MapSession(ctx, "claude", "s1", evs)
		if err != nil || res.Ran() || len(fake.Calls) != 1 {
			t.Errorf("flipped to %v: ran=%v err=%v calls=%d", !first, res.Ran(), err, len(fake.Calls))
		}
	}
}

// refuseFirst refuses its first call and answers the rest.
type refuseFirst struct {
	mu     sync.Mutex
	inputs []string
}

func (r *refuseFirst) Run(_ context.Context, _ model.Call, input string) (string, model.Usage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	if len(r.inputs) == 1 {
		return "", model.Usage{}, model.ErrRefusal
	}
	return "NONE\n", model.Usage{}, nil
}

// A salvage after a refusal sends the redacted prefix too.
func TestSalvageInputRedacted(t *testing.T) {
	tok := plantedToken()
	run := &refuseFirst{}
	m := mapper(store.NewMem(), run, nil)
	m.Redact = true
	if _, err := m.MapSession(context.Background(), "claude", "s1", secretSession(tok)); err != nil {
		t.Fatal(err)
	}
	if len(run.inputs) < 2 {
		t.Fatalf("inputs = %d, want a salvage call", len(run.inputs))
	}
	for i, in := range run.inputs {
		if strings.Contains(in, tok) || !strings.Contains(in, redactedToken) {
			t.Errorf("input %d not redacted:\n%s", i, in)
		}
	}
}

// Observe runs sessions at once through one fake.
func TestRedactedMapIsConcurrent(t *testing.T) {
	tok := plantedToken()
	fake := &model.Fake{Response: "NONE\n"}
	m := mapper(store.NewMem(), fake, redactRules)
	m.Redact = true
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.MapSession(context.Background(), "claude", "s"+string(rune('a'+i)), secretSession(tok))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(fake.Calls) != 8 {
		t.Fatalf("calls = %d", len(fake.Calls))
	}
	for _, c := range fake.Calls {
		if strings.Contains(c.Input, tok) {
			t.Error("an input holds the token")
		}
	}
}

// The reduce input redacts a record stored with the key off.
func TestReduceInputRedacted(t *testing.T) {
	tok := plantedToken()
	so := session("s1", "2026-11-05", "Pushed with "+tok+" in the URL.")
	so.Observations[0].Quote = "never paste " + tok
	so.Observations[0].Source = SourceOwner
	for _, on := range []bool{true, false} {
		r := &Reducer{Ledger: &Ledger{}, Clock: mapper(nil, nil, nil).Clock, RetireDays: 365, Redact: on}
		in := r.BuildInput([]SessionObservations{so})
		if got := strings.Contains(in, tok); got == on {
			t.Errorf("redact=%v: token in input = %v:\n%s", on, got, in)
		}
		if on && strings.Count(in, redactedToken) != 2 {
			t.Errorf("redact on: want text and quote redacted:\n%s", in)
		}
	}
}

// redactPair is a quote stored under one redaction setting and replayed
// under another.
type redactPair struct{ stored, on bool }

func (c redactPair) name() string {
	return "stored=" + strconv.FormatBool(c.stored) + ",redact=" + strconv.FormatBool(c.on)
}

var redactPairs = []redactPair{{true, true}, {false, false}, {true, false}, {false, true}}

// A replay and its reduce read redacted text, and a quote stored under
// either redaction setting still anchors the replay.
func TestReplayInputRedacted(t *testing.T) {
	tok := plantedToken()
	base := review.Resolve(t.TempDir())
	target := filepath.Join(base, "CLAUDE.md")
	writeFile(t, target, "- Existing rule.\n")
	load := func(h, s string) ([]events.Event, bool) {
		evs := replaySession()
		evs[0].Text += " with " + tok
		evs[2].Text = "no, use tabs not spaces with " + tok + " in that file"
		return evs, h == "claude" && s == "s1"
	}
	for _, c := range redactPairs {
		on := c.on
		so := session("s1", "2026-11-05", "Config files use tabs; the token was "+tok+".")
		so.Prompts = 2
		so.Observations[0].Quote = "use tabs not spaces with " + tok
		if c.stored {
			so.Observations[0].Quote = "use tabs not spaces with " + redactedToken
		}
		so.Observations[0].Source = SourceOwner
		fake := &model.Fake{Responses: []string{addProposal(target), "Verdict: repeats", "Verdict: avoids"}}
		r, dir := replayReducer(t, base, target, fake)
		r.Redact = on
		r.Replay.Load = load
		r.Replay.Redact = on
		if _, _, err := r.Run(context.Background(), []SessionObservations{so}, filepath.Join(dir, c.name())); err != nil {
			t.Fatal(err)
		}
		if len(fake.Calls) != 3 {
			t.Fatalf("%s: calls = %d, want the reduce and both replay arms", c.name(), len(fake.Calls))
		}
		for i, call := range fake.Calls {
			if got := strings.Contains(call.Input, tok); got == on {
				t.Errorf("%s: token in call %d = %v:\n%s", c.name(), i, got, call.Input)
			}
		}
		if on && strings.Count(fake.Calls[1].Input, redactedToken) != 3 {
			t.Errorf("%s: want the session and mistake redacted:\n%s", c.name(), fake.Calls[1].Input)
		}
	}
}

// An ablation reads redacted text, and a quote stored under either
// redaction setting still anchors its moment.
func TestAblationInputRedacted(t *testing.T) {
	tok := plantedToken()
	isolateGit(t)
	load := func(h, id string) ([]events.Event, bool) {
		evs, ok := loadOutgrownSession(h, id)
		if ok {
			evs[0].Text += " with " + tok
			evs[2].Text = "please quote the equals sign in " + tok + " next time"
		}
		return evs, ok
	}
	for _, c := range redactPairs {
		on := c.on
		base := review.Resolve(t.TempDir())
		repo := liveRepo(t, base, "home", map[string]string{"CLAUDE.md": "# Rules\n\n- " + outgrownRule + "\n"})
		target := filepath.Join(repo, "CLAUDE.md")
		ledger, window := outgrownLedger(target)
		window[0].Observations[0].Quote = "quote the equals sign in " + tok
		if c.stored {
			window[0].Observations[0].Quote = "quote the equals sign in " + redactedToken
		}
		fake := &model.Fake{Responses: []string{"## Proposals\n\n(none)\n", "Verdict: avoids"}}
		r := &Reducer{Runner: fake, Model: "opus", Ledger: ledger, Home: base, Targets: []string{target},
			Clock: mapper(nil, nil, nil).Clock, Redact: on,
			Replay: &Replayer{Runner: fake, Model: "sonnet", Load: load, Redact: on}}
		path, _, err := r.Run(context.Background(), window, filepath.Join(base, "state", "2026-11-11"))
		if err != nil {
			t.Fatal(err)
		}
		if len(fake.Calls) != 2 {
			t.Fatalf("%s: calls = %d, want the reduce and one ablation replay", c.name(), len(fake.Calls))
		}
		in := fake.Calls[1].Input
		if got := strings.Contains(in, tok); got == on {
			t.Errorf("%s: token in ablation input = %v:\n%s", c.name(), got, in)
		}
		if on && strings.Count(in, redactedToken) != 2 {
			t.Errorf("%s: want the session and mistake redacted:\n%s", c.name(), in)
		}
		if md, _ := os.ReadFile(path); !strings.Contains(string(md), "### retire: ") {
			t.Errorf("%s: no retire proposed:\n%s", c.name(), md)
		}
	}
}

// A marker is never cut in half by a truncation.
func TestRedactedMarkerSurvivesTruncation(t *testing.T) {
	tok := plantedToken()
	evs := []events.Event{
		ev(events.UserPrompt, "push it"),
		ev(events.AssistantText, strings.Repeat("x", assistantBudget-10)+" "+tok+" done"),
		{Kind: events.ToolResult, Tool: "Bash", Input: "git push", OK: events.Bool(false), Text: "rejected " + tok + strings.Repeat("y", 190)},
	}
	out := sessionText(evs, "", true)
	full := strings.Count(out, redactedToken)
	if strings.Contains(out, "ghp_") || strings.Count(out, "[REDACTED") != full || strings.Count(out, "github-token]") != full {
		t.Errorf("a marker was split:\n%s", out)
	}
}
