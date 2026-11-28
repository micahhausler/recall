package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/model"
)

// probeRunner records each model input by step and answers as that step.
type probeRunner struct {
	mu                     sync.Mutex
	maps, reduces, replays []string
}

func (r *probeRunner) Run(_ context.Context, _ model.Call, input string) (string, model.Usage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.Contains(input, "# MISTAKE"):
		r.replays = append(r.replays, input)
		if len(r.replays)%2 == 1 {
			return "Next: x\nVerdict: repeats\n", model.Usage{}, nil
		}
		return "Next: x\nVerdict: avoids\n", model.Usage{}, nil
	case strings.Contains(input, "# CANDIDATES"):
		r.reduces = append(r.reduces, input)
		i := strings.Index(input, "Candidate[")
		if i < 0 {
			return "## Proposals\n\n(none)\n", model.Usage{}, nil
		}
		id := input[i+len("Candidate["):]
		id = id[:strings.Index(id, "]")]
		return fmt.Sprintf("## Proposals\n\n### add: Tabs in configs\n- target: ~/.claude/CLAUDE.md\n"+
			"- rule: Use tabs, not spaces, in config files.\n- evidence: %s\n- why: the owner asked\n", id), model.Usage{}, nil
	}
	r.maps = append(r.maps, input)
	quote := ""
	if _, after, ok := strings.Cut(input, "[owner] no, "); ok {
		quote, _, _ = strings.Cut(after, "\n")
	}
	return "Quote: \"" + quote + "\"\nObservation[correction]: Config files use tabs, not spaces.\n", model.Usage{}, nil
}

// tokenTranscript writes a session whose prompts hold tok, the second a
// correction.
func tokenTranscript(t *testing.T, f *hookFixture, session, tok string, when time.Time) {
	t.Helper()
	dir := filepath.Join(f.home, ".claude", "projects", "p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := when.UTC().Format(time.RFC3339)
	cwd := filepath.Join(f.home, "w")
	lines := fmt.Sprintf(`{"type":"user","timestamp":%q,"cwd":%q,"entrypoint":"cli","message":{"role":"user","content":%q}}
{"type":"assistant","timestamp":%q,"message":{"model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"Formatted with spaces."}]}}
{"type":"user","timestamp":%q,"cwd":%q,"entrypoint":"cli","message":{"role":"user","content":%q}}
`, ts, cwd, "format the config file with "+tok, ts, ts, cwd, "no, use tabs not spaces with "+tok+" in that file")
	path := filepath.Join(dir, session+".jsonl")
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// The key, set or left at its default, reaches every model step: observe,
// propose, and replay.
func TestRedactReachesEveryModelCall(t *testing.T) {
	tok := "gh" + "p_" + strings.Repeat("A1b2", 9)
	const toml = "[learn]\nreview = \"branch\"\nreplay = true\n\n[hooks]\nmap = true\nlearn_every = 7\n"
	ctx := context.Background()
	// set nil leaves archive-chats.redact unset.
	run := func(t *testing.T, set *bool) (*probeRunner, bool) {
		f := newHookFixtureWith(t, toml).noOwnerEvidence()
		r := &probeRunner{}
		f.env.runner = r
		if set != nil {
			f.env.settings.Archive.Redact = *set
		}
		on := f.env.settings.Archive.Redact
		// s1 is observed under the key; s2 is stored with it off, so the
		// propose input proves its own redaction.
		tokenTranscript(t, f, "s1", tok, f.clk.T.Add(-9*time.Hour))
		captureStdout(t, func() {
			if code := learnMap(ctx, f.env, r, "30d", 0, false, false, 0, nil); code != 0 {
				t.Fatalf("observe = %d", code)
			}
		})
		if len(r.maps) != 1 {
			t.Fatalf("observe calls = %d", len(r.maps))
		}
		if got := strings.Contains(r.maps[0], tok); got == on {
			t.Errorf("observe input holds the token: %v, want %v:\n%s", got, !on, r.maps[0])
		}
		f.env.settings.Archive.Redact = false
		tokenTranscript(t, f, "s2", tok, f.clk.T.Add(-8*time.Hour))
		captureStdout(t, func() {
			if code := learnMap(ctx, f.env, r, "30d", 0, false, false, 0, nil); code != 0 {
				t.Fatalf("observe = %d", code)
			}
		})
		r.maps = r.maps[:1]
		f.env.settings.Archive.Redact = on
		captureStderr(t, func() {
			captureStdout(t, func() {
				if code := learnReduce(ctx, f.env, r, "", false, reduceWindow{}, false); code != 0 {
					t.Fatalf("propose = %d", code)
				}
			})
		})
		if len(r.maps) != 1 || len(r.reduces) != 1 || len(r.replays) == 0 {
			t.Fatalf("calls: %d observe, %d propose, %d replay", len(r.maps), len(r.reduces), len(r.replays))
		}
		return r, on
	}
	for _, tc := range []struct {
		name string
		set  *bool
		want bool
	}{
		{"redact=true", new(true), true},
		{"redact=false", new(false), false},
		{"redact=unset", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, on := run(t, tc.set)
			if on != tc.want {
				t.Fatalf("archive-chats.redact = %v, want %v", on, tc.want)
			}
			for step, inputs := range map[string][]string{"observe": r.maps, "propose": r.reduces, "replay": r.replays} {
				for _, in := range inputs {
					if got := strings.Contains(in, tok); got == on {
						t.Errorf("%s input holds the token: %v, want %v:\n%s", step, got, !on, in)
					}
				}
			}
		})
	}
}
