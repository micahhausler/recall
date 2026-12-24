package agy_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/harness/agy"
)

func openAgy(t *testing.T, source string) harness.Harness {
	t.Helper()
	h, err := agy.New(config.HarnessSettings{Source: source, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func writeFile(t *testing.T, path, body string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionID(t *testing.T) {
	h := openAgy(t, t.TempDir())
	for _, tc := range []struct {
		path string
		id   string
		ok   bool
	}{
		{"brain/sess-1/.system_generated/logs/transcript_full.jsonl", "sess-1", true},
		{"brain/sess-2/.system_generated/logs/transcript.jsonl", "sess-2", true},
		{"/home/you/.gemini/antigravity-cli/brain/sess-3/.system_generated/logs/transcript_full.jsonl", "sess-3", true},
		{"brain/sess-1/.system_generated/logs/chunks/transcript_full.jsonl", "", false},
		{"brain/sess-1/.system_generated/subagents/child-1.json", "", false},
		{"brain/sess-1/scratch/transcript_full.jsonl", "", false},
		{"brain/aaa/scratch/copy/bbb/.system_generated/logs/transcript_full.jsonl", "", false},
		{"../sess-1/.system_generated/logs/transcript_full.jsonl", "", false},
		{".system_generated/logs/transcript_full.jsonl", "", false},
	} {
		id, ok := h.SessionID(tc.path)
		if id != tc.id || ok != tc.ok {
			t.Errorf("SessionID(%q) = %q, %v; want %q, %v", tc.path, id, ok, tc.id, tc.ok)
		}
	}
}

func TestSessionsAndWeekFiles(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, ".gemini", "antigravity-cli", "brain")
	inWeek := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	beforeWeek := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)

	// Session with both transcript_full and transcript: full wins.
	writeFile(t, filepath.Join(source, "s-both", ".system_generated", "logs", "transcript.jsonl"), "{}\n", inWeek)
	writeFile(t, filepath.Join(source, "s-both", ".system_generated", "logs", "transcript_full.jsonl"), "{}\n", inWeek)
	// Session with only compact transcript.
	writeFile(t, filepath.Join(source, "s-compact", ".system_generated", "logs", "transcript.jsonl"), "{}\n", inWeek)
	// Session outside the week.
	writeFile(t, filepath.Join(source, "s-old", ".system_generated", "logs", "transcript_full.jsonl"), "{}\n", beforeWeek)
	// Subagent descriptor inside the week.
	writeFile(t, filepath.Join(source, "s-both", ".system_generated", "subagents", "child-1.json"), `{"workspaceUris":["file:///home/you/src/example"]}`, inWeek)
	// Excluded artifacts and subdirectories.
	for _, rel := range []string{
		"s-both/.system_generated/logs/chunks/transcript_full.jsonl",
		"s-both/.system_generated/steps/0.txt",
		"s-both/.system_generated/tasks/t1.log",
		"s-both/.system_generated/messages/m1.json",
		"s-both/scratch/notes.txt",
		"s-both/.user_uploaded/secret.pdf",
	} {
		writeFile(t, filepath.Join(source, filepath.FromSlash(rel)), "skip\n", inWeek)
	}

	h := openAgy(t, source)
	sessions, err := h.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	var gotSessions []string
	for _, s := range sessions {
		rel, _ := filepath.Rel(source, s.Path)
		gotSessions = append(gotSessions, filepath.ToSlash(rel))
	}
	wantSessions := []string{
		"s-both/.system_generated/logs/transcript_full.jsonl",
		"s-compact/.system_generated/logs/transcript.jsonl",
		"s-old/.system_generated/logs/transcript_full.jsonl",
	}
	if !slices.Equal(gotSessions, wantSessions) {
		t.Errorf("Sessions = %v, want %v", gotSessions, wantSessions)
	}

	week, err := h.WeekFiles(start, end)
	if err != nil {
		t.Fatal(err)
	}
	wantWeek := []string{
		"brain/s-both/.system_generated/logs/transcript_full.jsonl",
		"brain/s-both/.system_generated/subagents/child-1.json",
		"brain/s-compact/.system_generated/logs/transcript.jsonl",
	}
	if !slices.Equal(week, wantWeek) {
		t.Errorf("WeekFiles = %v, want %v", week, wantWeek)
	}
}

func TestReadSessionFixtures(t *testing.T) {
	h := openAgy(t, t.TempDir())

	read := func(name string) []events.Event {
		t.Helper()
		f, err := os.Open(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		evs, err := h.ReadSession(f, strings.TrimSuffix(name, ".jsonl"), "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}

	// Plain session: SYSTEM_MESSAGE skipped, USER_INPUT extracted, parallel tool calls correlated in FIFO order.
	plain := read("plain.jsonl")
	if len(plain) != 7 {
		t.Fatalf("plain events = %d (%+v), want 7", len(plain), plain)
	}
	if plain[0].Kind != events.UserPrompt || plain[0].Text != "run the tests and check README.md" {
		t.Errorf("plain[0] = %+v", plain[0])
	}
	if plain[1].Kind != events.AssistantText || plain[1].Model != "gemini-helium-low" {
		t.Errorf("plain[1] = %+v", plain[1])
	}
	if plain[2].Kind != events.ToolCall || plain[2].Tool != "read_file" || plain[2].Input != "/home/you/src/example/README.md" {
		t.Errorf("plain[2] = %+v", plain[2])
	}
	if plain[3].Kind != events.ToolCall || plain[3].Tool != "run_command" || plain[3].Input != "go test ./..." {
		t.Errorf("plain[3] = %+v", plain[3])
	}
	if plain[4].Kind != events.ToolResult || plain[4].Tool != "read_file" || plain[4].OK == nil || !*plain[4].OK || plain[4].Text != "# example\n" {
		t.Errorf("plain[4] = %+v", plain[4])
	}
	if plain[5].Kind != events.ToolResult || plain[5].Tool != "run_command" || plain[5].OK == nil || !*plain[5].OK {
		t.Errorf("plain[5] = %+v", plain[5])
	}
	if plain[6].Kind != events.AssistantText || plain[6].Text != "All tests pass." {
		t.Errorf("plain[6] = %+v", plain[6])
	}

	// Slash skill invocation.
	slash := read("slash_skill.jsonl")
	if len(slash) != 2 || slash[0].Kind != events.SlashCommand || slash[0].Skill != "demo-skill" ||
		slash[0].Text != "check layout" || slash[0].SkillDir != "/home/you/.gemini/config/skills/demo-skill" {
		t.Fatalf("slash = %+v", slash)
	}

	// Model-driven SKILL.md read emits SkillInvoked once.
	modelSkill := read("model_skill.jsonl")
	var skills []events.Event
	for _, e := range modelSkill {
		if e.Kind == events.SkillInvoked {
			skills = append(skills, e)
		}
	}
	if len(skills) != 1 || skills[0].Skill != "deploy-helper" || skills[0].SkillDir != "/home/you/.gemini/config/skills/deploy-helper" ||
		skills[0].Tool != "read_file" || skills[0].Input != "/home/you/.gemini/config/skills/deploy-helper/SKILL.md" {
		t.Fatalf("skills = %+v", skills)
	}

	// Errors, nonzero exit formatting, RUNNING, CANCELED, compact checkpoint, refusal, and torn last line.
	errs := read("errors.jsonl")
	var foundExit, foundMissing, foundRunning, foundCanceled, foundCompact, foundRefusal bool
	for _, e := range errs {
		switch {
		case e.Kind == events.ToolResult && e.Tool == "run_command" && e.Input == "go vet ./...":
			foundExit = e.OK != nil && !*e.OK && e.Text == "Exit code 1\n./main.go:3: undefined: foo\n"
		case e.Kind == events.ToolResult && e.Tool == "edit_file":
			foundMissing = e.OK != nil && !*e.OK && e.Text == "file does not exist"
		case e.Kind == events.ToolResult && e.Tool == "run_command" && e.Input == "sleep 60":
			foundRunning = e.OK == nil && strings.Contains(e.Text, "background task")
		case e.Kind == events.ToolResult && e.Tool == "run_command" && e.Input == "go test ./...":
			foundCanceled = e.OK != nil && !*e.OK && strings.TrimSpace(e.Text) == "Canceled by user."
		case e.Kind == events.Compact:
			foundCompact = e.Text == "Compacted earlier turns."
		case e.Kind == events.Refusal:
			foundRefusal = e.Text == "blocked by safety policy"
		}
	}
	if !foundExit || !foundMissing || !foundRunning || !foundCanceled || !foundCompact || !foundRefusal {
		t.Errorf("errors flags: exit=%v missing=%v running=%v canceled=%v compact=%v refusal=%v; evs=%+v",
			foundExit, foundMissing, foundRunning, foundCanceled, foundCompact, foundRefusal, errs)
	}

	// Subagent transcript has zero UserPrompt events.
	sub := read("subagent.jsonl")
	for _, e := range sub {
		if e.Kind == events.UserPrompt {
			t.Errorf("subagent emitted UserPrompt: %+v", e)
		}
	}
	if len(sub) != 3 || sub[0].Tool != "list_dir" || sub[0].Input != "/home/you/src/example/internal" {
		t.Errorf("subagent = %+v", sub)
	}
}

func TestReadSessionRedactsToolInput(t *testing.T) {
	h := openAgy(t, t.TempDir())
	tok := "gh" + "p_" + strings.Repeat("a1B2", 9)
	rec := `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-01T10:00:00Z","model":"gemini-helium-low","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"curl -H 'Authorization: Bearer ` + tok + `' https://example.com\""}}]}` + "\n"
	evs, err := h.ReadSession(strings.NewReader(rec), "s1", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || strings.Contains(evs[0].Input, tok) || !strings.Contains(evs[0].Input, "[REDACTED:") {
		t.Errorf("redacted tool input = %+v", evs)
	}
}

func TestReadSessionFileLocalCWDRecovery(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	source := filepath.Join(root, "brain")
	plain, err := os.ReadFile(filepath.Join("testdata", "plain.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := os.ReadFile(filepath.Join("testdata", "subagent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Subagent descriptor sets Sidechain and CWD.
	subPath := filepath.Join(source, "s-sub", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, subPath, string(sub), time.Time{})
	writeFile(t, filepath.Join(source, "s-meta", ".system_generated", "subagents", "s-sub.json"),
		`{"conversationId":"s-sub","workspaceUris":["file:///home/you/src/sub%20repo"]}`, time.Time{})

	// 2. cache/conversation_metadata.json resolves main session CWD.
	metaPath := filepath.Join(source, "s-meta", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, metaPath, string(plain), time.Time{})
	writeFile(t, filepath.Join(root, "cache", "conversation_metadata.json"),
		`{"conversations":{"s-meta":{"summary":{"WorkspaceURIs":["file:///home/you/src/meta-repo"],"Title":"private title"}}}}`, time.Time{})

	// 3. history.jsonl fallback.
	histPath := filepath.Join(source, "s-hist", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, histPath, string(plain), time.Time{})
	writeFile(t, filepath.Join(root, "history.jsonl"),
		`{"conversationId":"s-hist","workspace":"/home/you/src/hist-repo","display":"hi"}`+"\n", time.Time{})

	// 4. cache/last_conversations.json fallback.
	lastPath := filepath.Join(source, "s-last", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, lastPath, string(plain), time.Time{})
	writeFile(t, filepath.Join(root, "cache", "last_conversations.json"),
		`{"/home/you/src/last-repo":"s-last"}`, time.Time{})

	h := openAgy(t, source)
	for _, tc := range []struct {
		name      string
		path      string
		wantCWD   string
		sidechain bool
	}{
		{"subagent", subPath, "/home/you/src/sub repo", true},
		{"conversation_metadata", metaPath, "/home/you/src/meta-repo", false},
		{"history", histPath, "/home/you/src/hist-repo", false},
		{"last_conversations", lastPath, "/home/you/src/last-repo", false},
	} {
		evs, err := h.ReadSessionFile(tc.path, "laptop-a")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(evs) == 0 {
			t.Fatalf("%s: no events", tc.name)
		}
		for i, e := range evs {
			if e.CWD != tc.wantCWD || e.Sidechain != tc.sidechain {
				t.Errorf("%s event %d: cwd=%q sidechain=%v, want %q %v", tc.name, i, e.CWD, e.Sidechain, tc.wantCWD, tc.sidechain)
				break
			}
		}
	}
}

func TestArchiveRoundTripCWDRecoveryAndPrivacy(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	source := filepath.Join(root, "brain")
	plain, err := os.ReadFile(filepath.Join("testdata", "plain.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := os.ReadFile(filepath.Join("testdata", "subagent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	inWeek := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	oldWeek := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)

	// Main sessions in the week (one from conversation_metadata, one from history fallback),
	// one subagent in the week, and one main session from an earlier week.
	writeFile(t, filepath.Join(source, "s-main", ".system_generated", "logs", "transcript_full.jsonl"), string(plain), inWeek)
	writeFile(t, filepath.Join(source, "s-hist", ".system_generated", "logs", "transcript_full.jsonl"), string(plain), inWeek)
	writeFile(t, filepath.Join(source, "s-sub", ".system_generated", "logs", "transcript_full.jsonl"), string(sub), inWeek)
	writeFile(t, filepath.Join(source, "s-main", ".system_generated", "subagents", "s-sub.json"),
		`{"conversationId":"s-sub","workspaceUris":["file:///home/you/src/sub-repo"]}`, inWeek)
	writeFile(t, filepath.Join(source, "s-old", ".system_generated", "logs", "transcript_full.jsonl"), string(plain), oldWeek)

	// conversation_metadata.json holds entries across weeks plus private titles/previews.
	writeFile(t, filepath.Join(root, "cache", "conversation_metadata.json"), `{
		"conversations": {
			"s-main": {"summary": {"WorkspaceURIs": ["file:///home/you/src/main%20repo"], "Title": "secret-main-title", "Preview": "do not archive"}},
			"s-old":  {"summary": {"WorkspaceURIs": ["file:///home/you/src/old-repo"], "Title": "other-week-title"}}
		}
	}`, inWeek)
	writeFile(t, filepath.Join(root, "history.jsonl"),
		`{"conversationId":"s-hist","workspace":"/home/you/src/hist-repo","display":"private prompt"}`+"\n", inWeek)
	// Credential file beside brain/ must never be archived.
	writeFile(t, filepath.Join(root, "antigravity-oauth-token-unified"), "oauth-secret", inWeek)

	h := openAgy(t, source)
	files, err := h.WeekFiles(start, end)
	if err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(t.TempDir(), "week.tar.zst")
	opts := archive.OptionsFor(h, files, archive.Options{Redact: true})
	built, _, err := archive.BuildFile(filepath.Dir(h.SourceDir()), files, tarPath, opts)
	if err != nil {
		t.Fatal(err)
	}

	// Inspect raw archive members: filtered cache/conversation_metadata.json has only this week's
	// main sessions' WorkspaceURIs, no titles, no previews, no other-week IDs, and no credentials.
	memberData := readTarMembers(t, tarPath)
	if _, ok := memberData["antigravity-oauth-token-unified"]; ok {
		t.Fatal("OAuth token file was archived")
	}
	rawMeta, ok := memberData["cache/conversation_metadata.json"]
	if !ok {
		t.Fatalf("archive missing cache/conversation_metadata.json; files=%v", built.Files)
	}
	for _, forbidden := range []string{"secret-main-title", "do not archive", "other-week-title", "s-old", "old-repo", "private prompt"} {
		if strings.Contains(rawMeta, forbidden) {
			t.Errorf("archived metadata leaked %q:\n%s", forbidden, rawMeta)
		}
	}
	var decoded struct {
		Conversations map[string]json.RawMessage `json:"conversations"`
	}
	if err := json.Unmarshal([]byte(rawMeta), &decoded); err != nil {
		t.Fatalf("unreadable archived metadata: %v", err)
	}
	if len(decoded.Conversations) != 2 || decoded.Conversations["s-main"] == nil || decoded.Conversations["s-hist"] == nil {
		t.Errorf("archived metadata keys = %v, want only s-main and s-hist", decoded.Conversations)
	}

	// Reading the archive on another machine (pointing at an empty SourceDir) recovers
	// CWDs for both main sessions and the subagent.
	otherMachine := openAgy(t, filepath.Join(t.TempDir(), "brain"))
	evs, err := harness.ReadTarZst(otherMachine, tarPath, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	bySession := map[string]string{}
	sidechains := map[string]bool{}
	for _, e := range evs {
		bySession[e.Session] = e.CWD
		if e.Sidechain {
			sidechains[e.Session] = true
		}
	}
	wantCWDs := map[string]string{
		"s-main": "/home/you/src/main repo",
		"s-hist": "/home/you/src/hist-repo",
		"s-sub":  "/home/you/src/sub-repo",
	}
	wantSidechain := map[string]bool{
		"s-main": false,
		"s-hist": false,
		"s-sub":  true,
	}
	for id, want := range wantCWDs {
		if got := bySession[id]; got != want {
			t.Errorf("archive session %s cwd = %q, want %q", id, got, want)
		}
		if got := sidechains[id]; got != wantSidechain[id] {
			t.Errorf("archive session %s sidechain = %v, want %v", id, got, wantSidechain[id])
		}
	}

	// A custom harness with format = "agy" (e.g. Antigravity App) also recovers CWDs
	// on archive build and read.
	formatted, err := adapters.Open("agy-app", config.HarnessSettings{Source: source, Format: config.HarnessAgy, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	fFiles, err := formatted.WeekFiles(start, end)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Build(filepath.Dir(formatted.SourceDir()), fFiles, &buf, archive.OptionsFor(formatted, fFiles, archive.Options{})); err != nil {
		t.Fatal(err)
	}
	formattedOther, err := adapters.Open("agy-app", config.HarnessSettings{Source: filepath.Join(t.TempDir(), "brain"), Format: config.HarnessAgy, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fEvs, err := harness.ReadTarZstFrom(formattedOther, &buf, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range fEvs {
		if e.Harness != "agy-app" {
			t.Errorf("formatted event harness = %q, want agy-app", e.Harness)
			break
		}
		if want := wantCWDs[e.Session]; e.CWD != want {
			t.Errorf("formatted archive session %s cwd = %q, want %q", e.Session, e.CWD, want)
			break
		}
		if want := wantSidechain[e.Session]; e.Sidechain != want {
			t.Errorf("formatted archive session %s sidechain = %v, want %v", e.Session, e.Sidechain, want)
			break
		}
	}
}

func readTarMembers(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	tr := tar.NewReader(dec)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[hdr.Name] = string(b)
	}
}

func TestContextFiles(t *testing.T) {
	home := t.TempDir()
	gemini := filepath.Join(home, ".gemini")
	source := filepath.Join(gemini, "antigravity-cli", "brain")
	want := []string{
		filepath.Join(gemini, "GEMINI.md"),
		filepath.Join(gemini, "AGENTS.md"),
		filepath.Join(gemini, "config", "GEMINI.md"),
		filepath.Join(gemini, "config", "AGENTS.md"),
		filepath.Join(gemini, "config", "rules", "a.md"),
		filepath.Join(gemini, "config", "rules", "b.md"),
	}
	for _, p := range want {
		writeFile(t, p, "# rule\n", time.Time{})
	}
	// Non-markdown and nested files under rules/ are ignored (flat scan).
	writeFile(t, filepath.Join(gemini, "config", "rules", "nested", "deep.md"), "# deep\n", time.Time{})
	writeFile(t, filepath.Join(gemini, "config", "rules", "notes.txt"), "skip\n", time.Time{})

	h := openAgy(t, source)
	got := h.ContextFiles()
	if !slices.Equal(got, want) {
		t.Errorf("ContextFiles = %v, want %v", got, want)
	}
	if mems, err := h.Memories(); err != nil || len(mems) != 0 {
		t.Errorf("Memories = %v, %v; want none", mems, err)
	}
}

func TestCrossWeekSubagentDescriptor(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	source := filepath.Join(root, "brain")
	sub, err := os.ReadFile(filepath.Join("testdata", "subagent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)
	beforeStart := start.Add(-10 * time.Minute)
	afterStart := start.Add(5 * time.Minute)

	// Subagent descriptor written before the week boundary; transcript finishes inside the week.
	writeFile(t, filepath.Join(source, "s-parent", ".system_generated", "subagents", "s-sub.json"),
		`{"conversationId":"s-sub","workspaceUris":["file:///home/you/src/cross-week"]}`, beforeStart)
	writeFile(t, filepath.Join(source, "s-sub", ".system_generated", "logs", "transcript_full.jsonl"),
		string(sub), afterStart)

	h := openAgy(t, source)
	files, err := h.WeekFiles(start, end)
	if err != nil {
		t.Fatal(err)
	}
	wantFiles := []string{
		"brain/s-parent/.system_generated/subagents/s-sub.json",
		"brain/s-sub/.system_generated/logs/transcript_full.jsonl",
	}
	if !slices.Equal(files, wantFiles) {
		t.Fatalf("WeekFiles = %v, want %v", files, wantFiles)
	}

	tarPath := filepath.Join(t.TempDir(), "week.tar.zst")
	opts := archive.OptionsFor(h, files, archive.Options{})
	if _, _, err := archive.BuildFile(filepath.Dir(h.SourceDir()), files, tarPath, opts); err != nil {
		t.Fatal(err)
	}
	otherMachine := openAgy(t, filepath.Join(t.TempDir(), "brain"))
	evs, err := harness.ReadTarZst(otherMachine, tarPath, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 {
		t.Fatal("no events read from archive")
	}
	for i, e := range evs {
		if !e.Sidechain || e.CWD != "/home/you/src/cross-week" {
			t.Errorf("event %d: sidechain=%v cwd=%q, want true /home/you/src/cross-week", i, e.Sidechain, e.CWD)
			break
		}
	}
}

func TestNestedBrainCopyIgnored(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	source := filepath.Join(root, "brain")
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)
	beforeStart := start.Add(-24 * time.Hour)
	inWeek := start.Add(24 * time.Hour)

	staleLine := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-10-30T09:00:00Z","content":"<USER_REQUEST>\nstale copy\n</USER_REQUEST>"}` + "\n"
	liveLine := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-03T09:00:00Z","content":"<USER_REQUEST>\nlive session\n</USER_REQUEST>"}` + "\n"

	// Nested copy sorts before live "bbb" because "aaa" < "bbb".
	writeFile(t, filepath.Join(source, "aaa", "scratch", "copy", "bbb", ".system_generated", "logs", "transcript_full.jsonl"), staleLine, beforeStart)
	writeFile(t, filepath.Join(source, "aaa", "scratch", "copy", "parent", ".system_generated", "subagents", "bbb.json"),
		`{"workspaceUris":["file:///home/you/src/stale"]}`, inWeek)
	livePath := filepath.Join(source, "bbb", ".system_generated", "logs", "transcript_full.jsonl")
	writeFile(t, livePath, liveLine, inWeek)

	h := openAgy(t, source)
	sessions, err := h.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Path != livePath {
		t.Fatalf("Sessions = %+v, want only %s", sessions, livePath)
	}

	week, err := h.WeekFiles(start, end)
	if err != nil {
		t.Fatal(err)
	}
	wantWeek := []string{"brain/bbb/.system_generated/logs/transcript_full.jsonl"}
	if !slices.Equal(week, wantWeek) {
		t.Fatalf("WeekFiles = %v, want %v", week, wantWeek)
	}

	evs, err := h.ReadSessionFile(sessions[0].Path, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Text != "live session" || evs[0].Sidechain {
		t.Errorf("ReadSessionFile = %+v, want live session (not sidechain)", evs)
	}
}

func TestSubagentDescriptorWithoutWorkspaceURIsFallsBackToBatchMeta(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	source := filepath.Join(root, "brain")
	sub, err := os.ReadFile(filepath.Join("testdata", "subagent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)
	inWeek := start.Add(12 * time.Hour)

	writeFile(t, filepath.Join(source, "s-sub", ".system_generated", "logs", "transcript_full.jsonl"), string(sub), inWeek)
	writeFile(t, filepath.Join(source, "s-parent", ".system_generated", "subagents", "s-sub.json"),
		`{"conversationId":"s-sub"}`, inWeek)
	writeFile(t, filepath.Join(root, "cache", "conversation_metadata.json"),
		`{"conversations":{"s-sub":{"summary":{"WorkspaceURIs":["file:///home/you/src/fallback-repo"]}}}}`, inWeek)

	h := openAgy(t, source)
	files, err := h.WeekFiles(start, end)
	if err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(t.TempDir(), "week.tar.zst")
	opts := archive.OptionsFor(h, files, archive.Options{})
	if _, _, err := archive.BuildFile(filepath.Dir(h.SourceDir()), files, tarPath, opts); err != nil {
		t.Fatal(err)
	}
	otherMachine := openAgy(t, filepath.Join(t.TempDir(), "brain"))
	evs, err := harness.ReadTarZst(otherMachine, tarPath, "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 {
		t.Fatal("no events read from archive")
	}
	for i, e := range evs {
		if !e.Sidechain || e.CWD != "/home/you/src/fallback-repo" {
			t.Errorf("event %d: sidechain=%v cwd=%q, want true /home/you/src/fallback-repo", i, e.Sidechain, e.CWD)
			break
		}
	}
}
