package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// base returns a base config path inside a fresh temp dir.
func base(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "config.toml")
}

func TestLayeringAcrossDropIns(t *testing.T) {
	b := base(t)
	d := filepath.Dir(b)
	write(t, b, "host = \"laptop-a\"\n\n[store]\nkind = \"fs\"\npath = \"~/recall-store\"\n")
	write(t, filepath.Join(d, "config.d", "10-shared.toml"), "[store]\nkind = \"s3\"\n\n[store.s3]\nregion = \"us-west-2\"\n")
	write(t, filepath.Join(d, "config.d", "20-machine.toml"), "[store.s3]\nprofile = \"archive\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"host":             "laptop-a",
		"store.kind":       "s3",
		"store.path":       "~/recall-store",
		"store.s3.region":  "us-west-2",
		"store.s3.profile": "archive",
	} {
		if got, _ := c.Get(key); got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	// Tables merged: the later file's store.kind replaced the earlier one,
	// and the origin says which file and line set it.
	o, ok := c.Origin("store.kind")
	if !ok || !strings.HasSuffix(o.File, "10-shared.toml") || o.Line != 2 {
		t.Errorf("store.kind origin = %v %v, want 10-shared.toml:2", o, ok)
	}
	o, _ = c.Origin("host")
	if !strings.HasSuffix(o.File, "config.toml") || o.Line != 1 {
		t.Errorf("host origin = %v, want config.toml:1", o)
	}
}

func TestArrayAndInlineTableOrigins(t *testing.T) {
	b := base(t)
	write(t, b, `host = "laptop-a"

[recur]
env = ["PATH=/a", "A=1"]

[recur.jobs]
archive-chats = { schedule = "0 12 * * 1", command = "recall archive-chats run" }
`)
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	for key, line := range map[string]int{
		"recur.env":                        4,
		"recur.jobs.archive-chats.command": 7,
	} {
		o, ok := c.Origin(key)
		if !ok || o.Line != line {
			t.Errorf("%s origin = %v %v, want line %d", key, o, ok, line)
		}
	}
}

func TestArraysReplaceWhole(t *testing.T) {
	b := base(t)
	write(t, b, "[recur]\nenv = [\"PATH=/a\", \"A=1\"]\n")
	write(t, filepath.Join(filepath.Dir(b), "config.d", "10.toml"), "[recur]\nenv = [\"PATH=/b\"]\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Recur.Env) != 1 || s.Recur.Env[0] != "PATH=/b" {
		t.Errorf("env = %v, want the later array only", s.Recur.Env)
	}
}

func TestEnabledFalseDisablesJobAndHarness(t *testing.T) {
	b := base(t)
	write(t, b, `[recur.jobs.archive-chats]
schedule = "0 12 * * 1"
command = "recall archive-chats run"

[harness.claude]
source = "~/.claude/projects"
`)
	write(t, filepath.Join(filepath.Dir(b), "config.d", "99-off.toml"), `[recur.jobs.archive-chats]
enabled = false

[harness.claude]
enabled = false
`)
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Recur.Jobs) != 0 {
		t.Errorf("jobs = %v, want none", s.Recur.Jobs)
	}
	if off := s.Recur.Off["archive-chats"]; off.Command != "recall archive-chats run" || off.Schedule != "0 12 * * 1" || off.Source.File != b {
		t.Errorf("off = %+v, want the declared job", off)
	}
	if len(s.Harnesses) != 0 {
		t.Errorf("harnesses = %v, want none", s.Harnesses)
	}
}

func TestDisabledJobWithoutScheduleLoads(t *testing.T) {
	s, err := loadText(t, "[recur.jobs.later]\nenabled = false\n").Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, on := s.Recur.Jobs["later"]; on {
		t.Error("later is in Jobs")
	}
	if off, ok := s.Recur.Off["later"]; !ok || off.Command != "" || off.Source.File != "" {
		t.Errorf("off = %+v, %v; want later with no command", off, ok)
	}
	s, err = loadText(t, "[recur.jobs.later]\ncommand = \"\"\nenabled = false\n").Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if off := s.Recur.Off["later"]; off.Source.File == "" {
		t.Errorf("off = %+v, want the empty command's origin", off)
	}
}

func TestUnknownKeyNamesFileAndLine(t *testing.T) {
	b := base(t)
	write(t, b, "host = \"laptop-a\"\n")
	drop := filepath.Join(filepath.Dir(b), "config.d", "10.toml")
	write(t, drop, "[store]\nkind = \"fs\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	want, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings()) != 0 {
		t.Errorf("warnings = %v, want none", c.Warnings())
	}

	write(t, drop, "[store]\nkind = \"fs\"\nknid = \"oops\"\n")
	c, err = Load(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("settings = %+v, want %+v", got, want)
	}
	if _, ok := c.Get("store.knid"); ok {
		t.Error("Get still finds the ignored key")
	}
	if slices.Contains(c.Leaves(), "store.knid") {
		t.Error("Leaves still lists the ignored key")
	}
	ws := c.Warnings()
	if len(ws) != 1 {
		t.Fatalf("warnings = %v, want one", ws)
	}
	for _, want := range []string{"10.toml:3", `"store.knid"`, "ignored"} {
		if !strings.Contains(ws[0].String(), want) {
			t.Errorf("warning %q doesn't mention %s", ws[0], want)
		}
	}
}

func TestRemovedKeyWarningNamesReplacement(t *testing.T) {
	old := removedKeys
	t.Cleanup(func() { removedKeys = old })
	removedKeys = append(removedKeys, removedKey{pattern: "learn.gone", since: "0.4.0", text: "set learn.instead"}, removedKey{pattern: "old-table", since: "0.4.1", text: "use [new-table]"})
	b := base(t)
	write(t, b, "[learn]\ngone = 3\n\n[old-table.x]\ny = 1\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	ws := c.Warnings()
	if len(ws) != 2 {
		t.Fatalf("warnings = %v, want two", ws)
	}
	if s := ws[0].String(); !strings.Contains(s, `"learn.gone" was removed in v0.4.0, ignored; set learn.instead`) {
		t.Errorf("warning %q lacks the key or its replacement", s)
	}
	if s := ws[1].String(); !strings.Contains(s, `"old-table.x.y" was removed in v0.4.1, ignored; use [new-table]`) {
		t.Errorf("warning %q lacks the key or its replacement", s)
	}
	if _, ok := c.Get("old-table"); ok {
		t.Error("an emptied table is still there")
	}
}

func TestUnknownTableWarnsPerLeafInFileOrder(t *testing.T) {
	b := base(t)
	write(t, b, "[later]\nzeta = 1\nalpha = 2\nmid = 3\n")
	write(t, filepath.Join(filepath.Dir(b), "config.d", "10.toml"), "aaa = 1\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range c.Warnings() {
		got = append(got, w.Key)
	}
	want := []string{"later.zeta", "later.alpha", "later.mid", "aaa"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("warning keys = %v, want %v", got, want)
	}
}

func TestUnknownKeyUnderWildcard(t *testing.T) {
	b := base(t)
	write(t, b, "[harness.claude]\nsource = \"/src/claude\"\nnope = true\n\n[harness.kiro]\nalso_nope = 1\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := s.Harnesses["claude"]; !ok || h.Source != "/src/claude" {
		t.Errorf("claude = %+v, %v; want source /src/claude", h, ok)
	}
	if _, ok := s.Harnesses["kiro"]; ok {
		t.Error("a harness table holding only unknown keys turned the harness on")
	}
	if len(c.Warnings()) != 2 {
		t.Errorf("warnings = %v, want two", c.Warnings())
	}
}

func TestQuotedDottedKeysAreDropped(t *testing.T) {
	b := base(t)
	write(t, b, "[harness.claude]\nenabled = false\n\n[harness.kiro]\n\"a.b\" = 1\n\n[recur.jobs.\"w.x\"]\nschedule = \"0 12 * * 1\"\ncommand = \"true\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings()) != 3 {
		t.Errorf("warnings = %v, want three", c.Warnings())
	}
	if v, _ := c.Get("harness"); !reflect.DeepEqual(v, map[string]any{"claude": map[string]any{"enabled": false}}) {
		t.Errorf("harness = %v, want only claude", v)
	}
	if _, ok := c.Get("recur"); ok {
		t.Error("an ignored job table is still there")
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Harnesses["kiro"]; ok {
		t.Error("a harness table holding only an ignored key turned kiro on")
	}
	if len(s.Recur.Jobs) != 0 {
		t.Errorf("jobs = %v, want none", s.Recur.Jobs)
	}
}

func TestEmptyUnknownTableWarns(t *testing.T) {
	for text, at := range map[string]string{
		"[harness.kiro.future]\n":       "config.toml:1",
		"[harness.kiro]\nfuture = {}\n": "config.toml:2",
		"[future]\n":                    "config.toml:1",
	} {
		b := base(t)
		write(t, b, text)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		ws := c.Warnings()
		if len(ws) != 1 || !strings.Contains(ws[0].String(), at) || !strings.Contains(ws[0].String(), "future") {
			t.Errorf("%q: warnings = %v, want one naming %s", text, ws, at)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Harnesses["kiro"]; ok {
			t.Errorf("%q turned kiro on", text)
		}
	}
	b := base(t)
	write(t, b, "[harness.kiro]\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil || len(c.Warnings()) != 0 {
		t.Fatalf("settings %v, warnings %v", err, c.Warnings())
	}
	if _, ok := s.Harnesses["kiro"]; !ok {
		t.Error("an empty [harness.kiro] no longer turns kiro on")
	}
}

func TestKnownKeyWrongShapeStillFails(t *testing.T) {
	for _, text := range []string{
		"[store]\nkind = { a = 1 }\n",
		"store = \"fs\"\n",
	} {
		b := base(t)
		write(t, b, text)
		if _, err := Load(b); err == nil || !strings.Contains(err.Error(), "config.toml") {
			t.Errorf("Load(%q) = %v, want an error naming the file", text, err)
		}
	}
	b := base(t)
	write(t, b, "[learn]\nretire_days = \"four\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings("/home/you", "laptop-a"); err == nil {
		t.Error("a wrong type on a known key loaded")
	}
}

func TestMalformedFileNamesFileAndLine(t *testing.T) {
	b := base(t)
	write(t, b, "host = \"laptop-a\"\nnot toml ][\n")
	_, err := Load(b)
	if err == nil || !strings.Contains(err.Error(), "config.toml:2") {
		t.Fatalf("error %v doesn't name config.toml:2", err)
	}
}

func TestHomeExpansion(t *testing.T) {
	b := base(t)
	write(t, b, "[store]\npath = \"~/store\"\n\n[harness.claude]\nsource = \"$HOME/.claude/projects\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Store.Path != "/home/you/store" {
		t.Errorf("store.path = %q", s.Store.Path)
	}
	if s.Harnesses["claude"].Source != "/home/you/.claude/projects" {
		t.Errorf("claude source = %q", s.Harnesses["claude"].Source)
	}
}

func TestMissingConfigDirAndFiles(t *testing.T) {
	b := base(t) // nothing written at all
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	// Defaults apply: claude harness, fs store, archive settings.
	if s.Host != "laptop-a" || s.Store.Kind != "fs" || s.Learn.RetireDays != 90 {
		t.Errorf("defaults wrong: %+v", s)
	}
	if s.Harnesses["claude"].Source != "/home/you/.claude/projects" {
		t.Errorf("default claude harness missing: %+v", s.Harnesses)
	}
}

// A hidden file in config.d, like an editor's lock or an AppleDouble file,
// is not a drop-in.
func TestHiddenFilesAreNotDropIns(t *testing.T) {
	b := base(t)
	d := filepath.Join(filepath.Dir(b), "config.d")
	write(t, filepath.Join(d, "10-mine.toml"), "host = \"laptop-a\"\n")
	if err := os.Symlink("you@laptop-a.1234:1700000000", filepath.Join(d, ".#10-mine.toml")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(d, "._10-mine.toml"), "\x00\x05\x16\x07")
	c, err := Load(b)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if v, _ := c.Get("host"); v != "laptop-a" {
		t.Errorf("host = %v, want laptop-a", v)
	}
	if files, err := Files(b); err != nil || len(files) != 1 || filepath.Base(files[0]) != "10-mine.toml" {
		t.Errorf("Files = %v, %v; want only 10-mine.toml", files, err)
	}
}

// Drop-ins load, and Set's drop-in is read back, under a path that holds
// glob characters.
func TestDropInsUnderAPathWithGlobCharacters(t *testing.T) {
	b := filepath.Join(t.TempDir(), "a[b]c", "config.toml")
	write(t, b, "host = \"laptop-a\"\n")
	write(t, filepath.Join(filepath.Dir(b), "config.d", "10-mine.toml"), "[learn]\nretire_days = 30\n")
	if _, err := Set(b, "learn.budget", "500"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("learn.retire_days"); v != int64(30) {
		t.Errorf("learn.retire_days = %v, want the drop-in's 30", v)
	}
	if v, _ := c.Get("learn.budget"); v != int64(500) {
		t.Errorf("learn.budget = %v, want the 500 Set wrote", v)
	}
}

// A config.d that can't be read fails the load, as an unreadable file does.
func TestUnreadableConfigDFailsTheLoad(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	b := base(t)
	d := filepath.Join(filepath.Dir(b), "config.d")
	write(t, filepath.Join(d, "10-mine.toml"), "[store]\npath = \"~/elsewhere\"\n")
	if err := os.Chmod(d, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(d, 0o755) })
	if _, err := Load(b); err == nil || !strings.Contains(err.Error(), "config.d") {
		t.Errorf("Load = %v, want an error that names config.d", err)
	}
}

func TestSetWritesOnlyTheToolDropIn(t *testing.T) {
	b := base(t)
	d := filepath.Dir(b)
	write(t, b, "host = \"laptop-a\"   # hand-edited, with comments\n")
	write(t, filepath.Join(d, "config.d", "10-mine.toml"), "# mine\n[store]\nkind = \"fs\"\n")
	before := map[string][]byte{}
	for _, p := range []string{b, filepath.Join(d, "config.d", "10-mine.toml")} {
		data, _ := os.ReadFile(p)
		before[p] = data
	}

	target, err := Set(b, "store.kind", "s3")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(target) != SetFile {
		t.Errorf("wrote to %s", target)
	}
	if _, err := Set(b, "store.s3.region", "us-west-2"); err != nil {
		t.Fatal(err)
	}
	for p, data := range before {
		now, _ := os.ReadFile(p)
		if string(now) != string(data) {
			t.Errorf("%s changed:\n%s", p, now)
		}
	}
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("store.kind"); v != "s3" {
		t.Errorf("store.kind = %v, want the set value to win", v)
	}
	if v, _ := c.Get("store.s3.region"); v != "us-west-2" {
		t.Errorf("store.s3.region = %v", v)
	}
	data, _ := os.ReadFile(target)
	if !strings.HasPrefix(string(data), "# Managed by recall") {
		t.Errorf("drop-in lacks the managed header:\n%s", data)
	}
}

func TestSetValueTypes(t *testing.T) {
	b := base(t)
	if _, err := Set(b, "learn.retire_days", "8"); err != nil {
		t.Fatal(err)
	}
	if _, err := Set(b, "harness.claude.enabled", "false"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("learn.retire_days"); v != int64(8) {
		t.Errorf("retire_days = %v (%T), want int64 8", v, v)
	}
	if v, _ := c.Get("harness.claude.enabled"); v != false {
		t.Errorf("enabled = %v, want false", v)
	}
}

// Text shaped like a TOML date or time is a string for a string key.
func TestSetStringKeyTakesDateShapedText(t *testing.T) {
	for _, raw := range []string{"2026-01-01", "07:32:00", "2026-01-01T07:32:00", "2026-01-01T07:32:00Z"} {
		b := base(t)
		if _, err := Set(b, "store.s3.bucket", raw); err != nil {
			t.Errorf("Set store.s3.bucket %s: %v", raw, err)
			continue
		}
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := c.Get("store.s3.bucket"); v != raw {
			t.Errorf("store.s3.bucket = %#v, want the string %q", v, raw)
		}
	}
}

func TestSetRejectsUnknownKeys(t *testing.T) {
	b := base(t)
	if _, err := Set(b, "store.knid", "s3"); err == nil {
		t.Fatal("want an error for an unknown key")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(b), "config.d", SetFile)); !os.IsNotExist(err) {
		t.Error("a rejected set still wrote the drop-in")
	}
}

func TestSetBesideAnUnknownKey(t *testing.T) {
	b := base(t)
	drop := filepath.Join(filepath.Dir(b), "config.d", SetFile)
	write(t, drop, "[store]\nknid = \"oops\"\n")
	if _, err := Set(b, "store.kind", "fs"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(drop)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "knid") {
		t.Errorf("set dropped the key it doesn't know:\n%s", data)
	}
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("store.kind"); v != "fs" {
		t.Errorf("store.kind = %v, want fs", v)
	}
	if _, err := Set(b, "store.knid2", "x"); err == nil || !strings.Contains(err.Error(), `"store.knid2"`) {
		t.Errorf("set of an unknown key = %v, want an error naming it", err)
	}
}

func TestTypeErrorsNameTheOrigin(t *testing.T) {
	b := base(t)
	write(t, b, "[learn]\nretire_days = \"four\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Settings("/home/you", "laptop-a")
	if err == nil || !strings.Contains(err.Error(), "config.toml:2") {
		t.Fatalf("error %v doesn't name config.toml:2", err)
	}
}

func TestArchiveRedactIsOnUnlessOff(t *testing.T) {
	b := base(t)
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil || !s.Archive.Redact {
		t.Fatalf("default redact = %v, %v; want true", s.Archive.Redact, err)
	}
	write(t, b, "[archive-chats]\nredact = false\n")
	if c, err = Load(b); err != nil {
		t.Fatal(err)
	}
	if s, err = c.Settings("/home/you", "laptop-a"); err != nil || s.Archive.Redact {
		t.Fatalf("redact = %v, %v; want false", s.Archive.Redact, err)
	}
	write(t, b, "[archive-chats]\nredact = \"yes\"\n")
	if c, err = Load(b); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Settings("/home/you", "laptop-a"); err == nil || !strings.Contains(err.Error(), "wants a bool") {
		t.Fatalf("err = %v, want a type error", err)
	}
}

func TestJobMissingCommand(t *testing.T) {
	b := base(t)
	write(t, b, "[recur.jobs.x]\nschedule = \"0 12 * * 1\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Settings("/home/you", "laptop-a")
	if err == nil || !strings.Contains(err.Error(), "has no command") {
		t.Fatalf("err = %v, want has no command", err)
	}
}

func TestMapWorkersBounds(t *testing.T) {
	for _, tc := range []struct {
		value string
		ok    bool
		want  int
	}{
		{"", true, 4}, {"1", true, 1}, {"32", true, 32},
		{"0", false, 0}, {"-2", false, 0}, {"33", false, 0},
	} {
		b := base(t)
		text := "host = \"laptop-a\"\n"
		if tc.value != "" {
			text += "[learn]\nobserve_workers = " + tc.value + "\n"
		}
		write(t, b, text)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if !tc.ok {
			if err == nil || !strings.Contains(err.Error(), "learn.observe_workers must be 1 to 32") || !strings.Contains(err.Error(), "config.toml:3") {
				t.Errorf("observe_workers = %s: err = %v, want the bounds with file and line", tc.value, err)
			}
			continue
		}
		if err != nil || s.Learn.ObserveWorkers != tc.want {
			t.Errorf("observe_workers = %q: got %v, %v; want %d", tc.value, s, err, tc.want)
		}
	}
}

// A negative aging window is refused; 0 loads as the default.
func TestRetireDaysCantBeNegative(t *testing.T) {
	b := base(t)
	write(t, b, "[learn]\nretire_days = -1\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings("/home/you", "laptop-a"); err == nil || !strings.Contains(err.Error(), "config.toml:2: learn.retire_days can't be negative") {
		t.Errorf("retire_days = -1: err = %v, want a refusal with file and line", err)
	}
	write(t, b, "[learn]\nretire_days = 0\n")
	if c, err = Load(b); err != nil {
		t.Fatal(err)
	}
	if s, err := c.Settings("/home/you", "laptop-a"); err != nil {
		t.Errorf("retire_days = 0: %v", err)
	} else if s.Learn.RetireDays != DefaultRetireDays {
		t.Errorf("retire_days = 0 reads as %d, want %d", s.Learn.RetireDays, DefaultRetireDays)
	}
}

func TestExtensions(t *testing.T) {
	b := base(t)
	write(t, b, "host = \"laptop-a\"\n[extensions]\nkeep = [\"~/.config/recall/keep.md\", \"/etc/recall/team.md\"]\nlearn-reduce = []\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Extensions["keep"], ","); got != "/home/you/.config/recall/keep.md,/etc/recall/team.md" {
		t.Errorf("keep = %s", got)
	}
	if len(s.Extensions["learn-reduce"]) != 0 || len(s.Extensions["recur"]) != 0 {
		t.Errorf("extensions = %v", s.Extensions)
	}

	write(t, b, "host = \"laptop-a\"\n[extensions]\nkeep = \"~/one.md\"\n")
	c, err = Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings("/home/you", "laptop-a"); err == nil || !strings.Contains(err.Error(), "extensions.keep wants an array of file paths") {
		t.Errorf("err = %v, want a type error", err)
	}
}

func TestApplySettings(t *testing.T) {
	b := base(t)
	write(t, b, "host = \"laptop-a\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if l := s.Learn; l.ApplyModel != "sonnet" || l.Review != "pr" || l.Skills != "/home/you/.claude/skills" ||
		l.Bin != "/home/you/bin" || l.Check != "" ||
		l.EvidenceTrailer != "Co-Authored-By: Claude" || len(s.Keep.Public) != 0 {
		t.Errorf("defaults = %+v, keep %+v", l, s.Keep)
	}

	write(t, b, "host = \"laptop-a\"\n[learn]\napply_model = \"opus\"\nreview = \"branch\"\nskills = \"~/kit/skills\"\n"+
		"bin = \"~/kit/bin\"\ncheck = \"gitleaks stdin\"\n"+
		"evidence_trailer = \"Agent: laptop-a\"\n[keep]\npublic = [\"~/src/you\"]\n")
	if c, err = Load(b); err != nil {
		t.Fatal(err)
	}
	if s, err = c.Settings("/home/you", "laptop-a"); err != nil {
		t.Fatal(err)
	}
	if l := s.Learn; l.ApplyModel != "opus" || l.Review != "branch" || l.Skills != "/home/you/kit/skills" ||
		l.Bin != "/home/you/kit/bin" || l.Check != "gitleaks stdin" ||
		l.EvidenceTrailer != "Agent: laptop-a" {
		t.Errorf("set = %+v", l)
	}
	if strings.Join(s.Keep.Public, ",") != "/home/you/src/you" {
		t.Errorf("keep.public = %v", s.Keep.Public)
	}
}

// Init pins learn.runner only when the primary harness isn't the default
// one, so a default harness enabled later leaves the runner alone.
func TestFreshPinsRunner(t *testing.T) {
	for _, tc := range []struct {
		toml        string
		hasSessions bool
		want        string
	}{
		{"", false, ""},
		{"", true, ""},
		{"[harness.kiro]\n", true, ""},
		{"[harness.kiro]\n", false, `"kiro"`},
		{"[harness.claude]\nenabled = false\n[harness.kiro]\n", true, `"kiro"`},
		{"[harness.kiro]\n[learn]\nrunner = \"claude\"\n", false, ""},
		{"[harness.claude]\nenabled = true\n[harness.kiro]\n", false, ""},
	} {
		fakeSources(t, tc.hasSessions)
		c := loadText(t, tc.toml)
		for _, existing := range []bool{false, true} {
			a := DefaultAnswers()
			a.Reconfigure = existing
			a.Home = "/home/you"
			plan, _ := Fresh(c, a, "/usr/bin:/bin")
			got := ""
			for _, kv := range plan {
				if kv.Key == "learn.runner" {
					got = kv.Value
				}
			}
			if got != tc.want {
				t.Errorf("%q, sessions %v, reconfigure %v: learn.runner = %q, want %q", tc.toml, tc.hasSessions, existing, got, tc.want)
			}
		}
	}
	// A Kiro-only machine at init: kiro detected, nothing configured.
	fakeSources(t, false)
	a := DefaultAnswers()
	a.Detected, a.Home = []string{HarnessKiro}, "/home/you"
	plan, _ := Fresh(loadText(t, ""), a, "")
	if got := planKeys(plan); !strings.HasPrefix(got, `harness.kiro.enabled=true learn.runner="kiro" `) {
		t.Errorf("Kiro-only plan = %s", got)
	}
	// No pin when that agent's CLI isn't on PATH.
	a.NoCLI = []string{HarnessKiro}
	plan, _ = Fresh(loadText(t, ""), a, "")
	if got := planKeys(plan); strings.Contains(got, "learn.runner") {
		t.Errorf("Kiro-only plan, kiro-cli missing = %s", got)
	}
}

// Init writes the runner answer it was given, and says what it replaces.
func TestFreshRunnerAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, toml string
		a          func(*Answers)
		value, why string
	}{
		{"unset", "", func(a *Answers) {}, `"kiro"`, "as init sets it"},
		{"set", "[learn]\nrunner = \"claude\"\n", func(a *Answers) {},
			`"kiro"`, `as init sets it, in place of "claude" set before`},
		{"set the same, reconfigure", "[learn]\nrunner = \"kiro\"\n", func(a *Answers) { a.Reconfigure = true },
			`"kiro"`, "as init sets it"},
		{"set, turned off", "[learn]\nrunner = \"claude\"\n", func(a *Answers) { a.Off = []string{"claude"} },
			`"kiro"`, `as init sets it, in place of "claude" set before`},
	} {
		b := base(t)
		write(t, b, tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		a := DefaultAnswers()
		a.Detected = []string{"claude", "kiro"}
		a.Runner = "kiro"
		tc.a(&a)
		plan, _ := Fresh(c, a, "/usr/bin:/bin")
		var got KV
		for _, kv := range plan {
			if kv.Key == "learn.runner" {
				got = kv
			}
		}
		if got.Value != tc.value || got.Why != tc.why {
			t.Errorf("%s: learn.runner = %s, %q; want %s, %q", tc.name, got.Value, got.Why, tc.value, tc.why)
		}
		if tc.name == "unset" {
			if len(plan) < 2 || plan[0].Key != "harness.kiro.enabled" || plan[1].Key != "learn.runner" {
				t.Errorf("%s: plan = %s; want learn.runner right after the harness keys", tc.name, planKeys(plan))
			}
		}
	}
}

// With gives the settings a plan would leave, the same as writing it, and leaves c as it was.
func TestWithMatchesSet(t *testing.T) {
	base := filepath.Join(t.TempDir(), "config.toml")
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	plan := []KV{{Key: "learn.review", Value: `"branch"`}, {Key: "recur.env", Value: `["PATH=/usr/bin"]`}}
	in, err := c.With(plan).Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.Settings("/home/you", "laptop-a"); err != nil || s.Learn.Review != "pr" || len(s.Recur.Env) != 0 {
		t.Errorf("With changed c: %+v, %v", s, err)
	}
	if _, err := os.Stat(filepath.Dir(base)); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(base)); len(entries) != 0 {
		t.Errorf("With wrote %v", entries)
	}
	for _, kv := range plan {
		if _, err := Set(base, kv.Key, kv.Value); err != nil {
			t.Fatal(err)
		}
	}
	if c, err = Load(base); err != nil {
		t.Fatal(err)
	}
	written, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, written) {
		t.Errorf("With = %+v\nSet = %+v", in, written)
	}
}

// The removed review channel fails with the fix when a config still names
// it, and its old key is no longer in the schema.
func TestInboxReviewIsRemoved(t *testing.T) {
	b := base(t)
	write(t, b, "[learn]\nreview = \"inbox\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Settings("/home/you", "laptop-a")
	if err == nil || !strings.Contains(err.Error(), "removed") || !strings.Contains(err.Error(), "\"branch\"") {
		t.Errorf("err = %v, want the removal explained with branch as the fix", err)
	}
	// The old learn.inbox key is no longer in the schema.
	write(t, b, "[learn]\ninbox = \"~/somewhere\"\n")
	if c, err := Load(b); err != nil || len(c.Warnings()) != 1 || c.Warnings()[0].Key != "learn.inbox" {
		t.Errorf("Load = %v, want learn.inbox ignored with a warning", err)
	}
}

func TestKiroDefaults(t *testing.T) {
	fakeSources(t, true)
	b := base(t)
	write(t, b, "[harness.kiro]\n\n[learn]\nrunner = \"kiro\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Harnesses["kiro"].Source != "/home/you/.kiro/sessions" || s.Harnesses["claude"].Source == "" {
		t.Errorf("harnesses = %+v", s.Harnesses)
	}
	want := []string{"/home/you/.claude/CLAUDE.md", "/home/you/.kiro/steering/AGENTS.md"}
	if strings.Join(s.Learn.Targets, ",") != strings.Join(want, ",") {
		t.Errorf("targets = %v, want %v", s.Learn.Targets, want)
	}
	if s.Learn.ObserveModel != "auto" || s.Learn.ProposeModel != "auto" {
		t.Errorf("models = %q, %q; want auto for kiro", s.Learn.ObserveModel, s.Learn.ProposeModel)
	}
	if s.Learn.Skills != "/home/you/.kiro/skills" || s.Learn.EvidenceTrailer != "Co-Authored-By: Kiro" {
		t.Errorf("skills, trailer = %q, %q; want kiro's", s.Learn.Skills, s.Learn.EvidenceTrailer)
	}
}

func TestKiroOnlyTargetsAndExplicitModels(t *testing.T) {
	b := base(t)
	write(t, b, "[harness.claude]\nenabled = false\n\n[harness.kiro]\n\n[learn]\nrunner = \"kiro\"\nobserve_model = \"claude-sonnet-5.5\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.Learn.Targets, ",") != "/home/you/.kiro/steering/AGENTS.md" {
		t.Errorf("targets = %v", s.Learn.Targets)
	}
	if s.Learn.ObserveModel != "claude-sonnet-5.5" || s.Learn.ProposeModel != "auto" {
		t.Errorf("models = %q, %q", s.Learn.ObserveModel, s.Learn.ProposeModel)
	}
}

// A dry run or help runs no step.
func TestRunsStepSkipsDryRun(t *testing.T) {
	for _, cmd := range []string{"recall propose --dry-run", "recall observe --since 7d --dry-run", "recall sync --help", "recall propose -h"} {
		for _, step := range LoopSteps {
			if RunsStep(cmd, step) {
				t.Errorf("%q runs %s", cmd, step)
			}
		}
	}
	if !RunsStep("recall propose --dry-run; recall propose", "propose") {
		t.Error("a real propose after a dry run doesn't count")
	}
}

func TestRecurJobRuns(t *testing.T) {
	r := RecurSettings{Jobs: map[string]Job{
		"weekly": {Command: "recall archive-chats run; recall learn map --since 15d"},
	}}
	if !r.JobRuns("archive") || !r.JobRuns("observe") {
		t.Error("a chained command should run both its steps")
	}
	if r.JobRuns("propose") {
		t.Error("nothing runs propose, but the step reads as run")
	}
	r = RecurSettings{Jobs: map[string]Job{
		"weekly": {Command: "recall archive && /usr/local/bin/recall observe --idle 6h; recall propose"},
	}}
	for _, step := range LoopSteps {
		if !r.JobRuns(step) {
			t.Errorf("the new spellings should run %q", step)
		}
	}
}

// Each step matches its old and new spelling on whole words, so plumbing
// that shares a prefix never reads as the step.
func TestRunsStep(t *testing.T) {
	for _, tc := range []struct {
		command, step string
		want          bool
	}{
		{"recall archive-chats run", "archive", true},
		{"recall archive-chats", "archive", true},
		{"recall archive-chats --lookback 4", "archive", true},
		{"recall archive", "archive", true},
		{"recall archive --dry-run", "archive", false},
		{"recall archive-chats check", "archive", false},
		{"recall archive-chats info", "archive", false},
		{"recall archive-chats build 2026-W45 out.tar.zst", "archive", false},
		{"recall archive build 2026-W45 out.tar.zst", "archive", false},
		{"recall archive-chats setup", "archive", false},
		{"recall learn map --since 15d", "observe", true},
		{"recall observe", "observe", true},
		{"recall observe-later", "observe", false},
		{"recall learn mapper", "observe", false},
		{"recall learn run", "propose", true},
		{"recall propose --force", "propose", true},
		{"recall learn reduce", "propose", false},
		{"recall proposals", "propose", false},
		{"backup-home", "archive", false},
		{"recall learn run; recall archive", "archive", true},
		{"cd /tmp && recall learn map", "observe", true},
		{"recall archive >> /var/log/recall.log 2>&1", "archive", true},
		{"recall archive 2>&1 | logger", "archive", true},
		{"recall archive # weekly", "archive", true},
		{"recall archive-chats >> log", "archive", true},
		{"recall archive-chats &>log", "archive", true},
		{"recall archive < /dev/null", "archive", true},
		{"recall archive-chats run>log", "archive", true},
		{"recall learn map>log", "observe", true},
		{"recall learn run 2>log", "propose", true},
		{"recall archive&", "archive", true},
		{"recall archive build x y >> log", "archive", false},
		{"# recall archive", "archive", false},
		{"echo hi # recall propose", "propose", false},
		{"recall sync", "archive", true},
		{"recall sync", "observe", true},
		{"recall sync --force", "propose", true},
		{"recall recur sync", "archive", false},
		{"recall recur sync", "observe", false},
		{"recall recur sync", "propose", false},
		{"recall syncer", "observe", false},
	} {
		if got := RunsStep(tc.command, tc.step); got != tc.want {
			t.Errorf("RunsStep(%q, %q) = %v, want %v", tc.command, tc.step, got, tc.want)
		}
	}
}

// The credential command is a program and its arguments, with a timeout;
// unset, recall uses the machine's own gh login.
func TestReviewAssignees(t *testing.T) {
	b := base(t)
	write(t, b, "host = \"laptop-a\"\n")
	settings := func() *Settings {
		t.Helper()
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := settings().Review.Assignees; got != nil {
		t.Errorf("unset: %v, want no one", got)
	}
	write(t, b, "[review]\nassignees = [\"you\", \"teammate\"]\n")
	if got := settings().Review.Assignees; strings.Join(got, ",") != "you,teammate" {
		t.Errorf("set: %v", got)
	}

	for body, want := range map[string]string{
		"[review]\nassignees = \"you\"\n":      "wants an array of strings",
		"[review]\nassignees = [\"you\", 7]\n": "wants an array of strings",
		"[review]\nassignees = [\"@you\"]\n":   "isn't a login",
		"[review]\nassignees = [\"\"]\n":       "isn't a login",
	} {
		b := base(t)
		write(t, b, body)
		c, err := Load(b)
		if err == nil {
			_, err = c.Settings("/home/you", "laptop-a")
		}
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "config.toml") {
			t.Errorf("%q: err = %v, want %q naming the file", body, err, want)
		}
	}
}

func TestReviewCredentials(t *testing.T) {
	b := base(t)
	write(t, b, "host = \"laptop-a\"\n")
	settings := func() *Settings {
		t.Helper()
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if cred := settings().Review.Credentials; cred.Command != nil || cred.Timeout != 30*time.Second {
		t.Errorf("unset: %+v, want no command and the 30s default", cred)
	}
	write(t, b, "[review.credentials]\ncommand = [\"~/bin/recall-credential\", \"token\", \"~\"]\ntimeout = \"5s\"\n")
	cred := settings().Review.Credentials
	if strings.Join(cred.Command, " ") != "/home/you/bin/recall-credential token ~" || cred.Timeout != 5*time.Second {
		t.Errorf("set: %+v, want the program's ~ expanded, the arguments as written, and 5s", cred)
	}

	for body, want := range map[string]string{
		"[review.credentials]\ncommand = \"recall-credential token\"\n": "wants an array of strings",
		"[review.credentials]\ncommand = []\n":                          "names no program",
		"[review.credentials]\ncommand = [\"x\", 7]\n":                  "wants an array of strings",
		"[review.credentials]\ncommand = [\"x\"]\ntimeout = 30\n":       "wants a duration string",
		"[review.credentials]\ncommand = [\"x\"]\ntimeout = \"soon\"\n": "isn't a positive duration",
		"[review.credentials]\ncommand = [\"x\"]\ntimeout = \"-1s\"\n":  "isn't a positive duration",
	} {
		b := base(t)
		write(t, b, body)
		c, err := Load(b)
		if err == nil {
			_, err = c.Settings("/home/you", "laptop-a")
		}
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "config.toml") {
			t.Errorf("%q: err = %v, want %q naming the file", body, err, want)
		}
	}
}

// With Claude Code off, the loop's defaults move to the harness that is on,
// so a Kiro-only machine needs nothing under ~/.claude; a key the owner set
// still wins, and with Claude Code on nothing moves.
func TestPrimaryHarnessDefaults(t *testing.T) {
	fakeSources(t, true)
	for _, tc := range []struct {
		name, toml                     string
		runner, skills, model, trailer string
	}{
		{"kiro only", "[harness.claude]\nenabled = false\n\n[harness.kiro]\n",
			"kiro", "/home/you/.kiro/skills", "auto", "Co-Authored-By: Kiro"},
		{"kiro only, keys set", "[harness.claude]\nenabled = false\n\n[harness.kiro]\n\n[learn]\nrunner = \"claude\"\nskills = \"/s\"\n",
			"claude", "/s", "sonnet", "Co-Authored-By: Claude"},
		{"both on", "[harness.kiro]\n",
			"claude", "/home/you/.claude/skills", "sonnet", "Co-Authored-By: Claude"},
		{"both enabled, runner kiro", "[harness.kiro]\n\n[learn]\nrunner = \"kiro\"\n",
			"kiro", "/home/you/.kiro/skills", "auto", "Co-Authored-By: Kiro"},
		{"both enabled, unknown runner", "[harness.kiro]\n\n[learn]\nrunner = \"other\"\n",
			"other", "/home/you/.claude/skills", "sonnet", "Co-Authored-By: Claude"},
		{"neither on", "[harness.claude]\nenabled = false\n",
			"claude", "/home/you/.claude/skills", "sonnet", "Co-Authored-By: Claude"},
	} {
		b := base(t)
		write(t, b, tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		l := s.Learn
		if l.EvidenceTrailer != tc.trailer {
			t.Errorf("%s: evidence trailer = %q, want %q", tc.name, l.EvidenceTrailer, tc.trailer)
		}
		if l.Runner != tc.runner || l.Skills != tc.skills || l.ObserveModel != tc.model || l.ApplyModel != tc.model {
			t.Errorf("%s: runner, skills, map model, apply model = %q, %q, %q, %q; want %q, %q, %q, %q",
				tc.name, l.Runner, l.Skills, l.ObserveModel, l.ApplyModel, tc.runner, tc.skills, tc.model, tc.model)
		}
	}
}

// A harness recall doesn't know reads in a known one's format from its own
// source, and adds no target and no runner.
func TestHarnessFormat(t *testing.T) {
	fakeSources(t, true)
	b := base(t)
	write(t, b, "[harness.work]\nformat = \"claude\"\nsource = \"~/.other-claude/projects\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if h := s.Harnesses["work"]; h.Format != "claude" || h.Source != "/home/you/.other-claude/projects" || !h.Enabled {
		t.Errorf("work = %+v", h)
	}
	if strings.Join(s.Learn.Targets, ",") != "/home/you/.claude/CLAUDE.md" || s.Learn.Runner != "claude" {
		t.Errorf("targets %v, runner %q", s.Learn.Targets, s.Learn.Runner)
	}
}

func TestHarnessFormatErrors(t *testing.T) {
	for _, tc := range []struct{ toml, want string }{
		{"[harness.kiro]\nformat = \"claude\"\n", "is a harness recall knows"},
		{"[harness.work]\nformat = \"other\"\nsource = \"/w\"\n", "claude, codex, kiro, agy, events"},
		{"[harness.claude]\nformat = \"events\"\n", "is a harness recall knows"},
		{"[harness.analysis]\nformat = \"events\"\n", "store prefix"},
		{"[harness.hits]\nformat = \"events\"\n", "store prefix"},
		{"[harness.reviews]\nformat = \"events\"\n", "store prefix"},
		{"[harness.ledger]\nformat = \"events\"\n", "store prefix"},
		{"[harness.learn]\nformat = \"events\"\n", "store prefix"},
		{"[harness.evidence-github]\nformat = \"events\"\n", "store prefix"},
		{"[harness.analysis]\nformat = \"claude\"\nsource = \"/w\"\n", "store prefix"},
		{"[harness.work]\nformat = \"claude\"\n", "no source"},
	} {
		b := base(t)
		write(t, b, tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Settings("/home/you", "laptop-a")
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "config.toml:") {
			t.Errorf("%q: err = %v, want %q with its origin", tc.toml, err, tc.want)
		}
	}
}

// An events harness's source defaults to its import directory, and it
// adds no target and no runner.
func TestHarnessFormatEvents(t *testing.T) {
	fakeSources(t, true)
	b := base(t)
	write(t, b, "[harness.chat]\nformat = \"events\"\n\n[harness.notes]\nformat = \"events\"\nsource = \"~/notes/events\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if h := s.Harnesses["chat"]; h.Format != FormatEvents || h.Source != "/home/you/.local/state/recall/import/chat/sessions" || !h.Enabled {
		t.Errorf("chat = %+v", h)
	}
	if h := s.Harnesses["notes"]; h.Source != "/home/you/notes/events" {
		t.Errorf("notes = %+v", h)
	}
	if strings.Join(s.Learn.Targets, ",") != "/home/you/.claude/CLAUDE.md" || s.Learn.Runner != "claude" {
		t.Errorf("targets %v, runner %q", s.Learn.Targets, s.Learn.Runner)
	}
}

func TestHarnessImport(t *testing.T) {
	b := base(t)
	write(t, b, "[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ncommand = [\"~/bin/chat-history\", \"--all\"]\ntimeout = \"2m\"\n\n"+
		"[harness.notes]\nformat = \"events\"\n\n[harness.notes.import]\ncommand = [\"notes-export\"]\n\n[harness.plain]\nformat = \"events\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	chat := s.Harnesses["chat"].Import
	if chat == nil || strings.Join(chat.Command, " ") != "/home/you/bin/chat-history --all" || chat.Timeout != 2*time.Minute {
		t.Errorf("chat import = %+v", chat)
	}
	notes := s.Harnesses["notes"].Import
	if notes == nil || strings.Join(notes.Command, " ") != "notes-export" || notes.Timeout != DefaultImportTimeout {
		t.Errorf("notes import = %+v", notes)
	}
	if s.Harnesses["plain"].Import != nil {
		t.Errorf("an events harness with no import table has %+v", s.Harnesses["plain"].Import)
	}
}

func TestHarnessImportErrors(t *testing.T) {
	for _, tc := range []struct{ toml, want, line string }{
		{"[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\n", "has no command", "config.toml:4"},
		{"[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ntimeout = \"1m\"\n", "has no command", "config.toml:4"},
		{"[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ncommand = []\n", "names no program", "config.toml:5"},
		{"[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ncommand = \"chat\"\n", "an array of strings", "config.toml:5"},
		{"[harness.chat]\nformat = \"events\"\n\n[harness.chat.import]\ncommand = [\"chat\"]\ntimeout = \"soon\"\n", "positive duration", "config.toml:6"},
		{"[harness.work]\nformat = \"claude\"\nsource = \"/w\"\n\n[harness.work.import]\ncommand = [\"chat\"]\n", "format = \"events\"", "config.toml:5"},
	} {
		b := base(t)
		write(t, b, tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Settings("/home/you", "laptop-a")
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.line) {
			t.Errorf("%q: err = %v, want %q at %s", tc.toml, err, tc.want, tc.line)
		}
	}
}

func TestEffortLevels(t *testing.T) {
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		b := base(t)
		write(t, b, fmt.Sprintf("[learn]\nobserve_effort = %q\npropose_effort = %q\napply_effort = %q\n", level, level, level))
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if err != nil {
			t.Fatalf("%s: %v", level, err)
		}
		if l := s.Learn; l.ObserveEffort != level || l.ProposeEffort != level || l.ApplyEffort != level {
			t.Errorf("%s: efforts = %q, %q, %q", level, l.ObserveEffort, l.ProposeEffort, l.ApplyEffort)
		}
	}
	b := base(t)
	write(t, b, "")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if l := s.Learn; l.ObserveEffort != "" || l.ProposeEffort != "" || l.ApplyEffort != "" {
		t.Errorf("default efforts = %q, %q, %q; want empty", l.ObserveEffort, l.ProposeEffort, l.ApplyEffort)
	}
}

// Each effort key takes the runner's own levels, and names the runner and
// its levels when it doesn't.
func TestEffortUnknownLevel(t *testing.T) {
	for _, c := range []struct{ runner, level, want string }{
		{"claude", "extreme", "claude runner takes; want one of low, medium, high, xhigh, max"},
		{"claude", "none", "claude runner takes"},
		{"kiro", "minimal", "kiro runner takes; want one of none, low, medium, high, xhigh, max"},
	} {
		for _, key := range []string{"observe_effort", "propose_effort", "apply_effort"} {
			b := base(t)
			write(t, b, fmt.Sprintf("[learn]\nrunner = %q\n%s = %q\n", c.runner, key, c.level))
			cfg, err := Load(b)
			if err != nil {
				t.Fatal(err)
			}
			_, err = cfg.Settings("/home/you", "laptop-a")
			if err == nil || !strings.Contains(err.Error(), "learn."+key) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s %s = %q: err = %v, want %q", c.runner, key, c.level, err, c.want)
			}
		}
	}
	b := base(t)
	write(t, b, "[learn]\nrunner = \"kiro\"\nobserve_effort = \"none\"\n")
	cfg, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := cfg.Settings("/home/you", "laptop-a"); err != nil || s.Learn.ObserveEffort != "none" {
		t.Errorf("kiro observe_effort none: %v", err)
	}
}

func TestRepoNotes(t *testing.T) {
	for _, tc := range []struct {
		name, toml, want, err string
	}{
		{"unset", "[learn]\nrepos = [\"~/src/notes\"]\n", "", ""},
		{"inside a repo", "[learn]\nrepos = [\"~/src/notes\"]\nrepo_notes = \"~/src/notes/repo-notes\"\n", "/home/you/src/notes/repo-notes", ""},
		{"no repos", "[learn]\nrepo_notes = \"~/src/notes/repo-notes\"\n", "/home/you/src/notes/repo-notes", ""},
		{"public", "[learn]\nrepos = [\"~/src/notes\"]\nrepo_notes = \"~/src/notes/repo-notes\"\n[keep]\npublic = [\"~/src/notes\"]\n", "", "is under keep.public"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := filepath.Join(t.TempDir(), "config.toml")
			write(t, b, "host = \"laptop-a\"\n"+tc.toml)
			c, err := Load(b)
			if err != nil {
				t.Fatal(err)
			}
			s, err := c.Settings("/home/you", "laptop-a")
			switch {
			case tc.err == "" && err != nil:
				t.Fatal(err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Fatalf("err = %v, want %q", err, tc.err)
			case tc.err == "" && s.Learn.RepoNotes != tc.want:
				t.Errorf("repo_notes = %q, want %q", s.Learn.RepoNotes, tc.want)
			}
		})
	}
}

// A keep.public entry and learn.repo_notes are absolute once expanded,
// since the public checks compare them with absolute paths.
func TestPublicPathsMustBeAbsolute(t *testing.T) {
	t.Setenv("RECALL_TEST_SET", "/srv")
	for _, tc := range []struct{ toml, want string }{
		{"[keep]\npublic = [\"src/pub\"]\n", "config.toml:2: keep.public \"src/pub\" isn't an absolute path"},
		{"[keep]\npublic = [\"~/ok\", \"$RECALL_TEST_UNSET/src/pub\"]\n", "config.toml:2: keep.public \"$RECALL_TEST_UNSET/src/pub\" reads $RECALL_TEST_UNSET"},
		{"[learn]\nrepo_notes = \"src/notes/repo-notes\"\n", "config.toml:2: learn.repo_notes \"src/notes/repo-notes\" isn't an absolute path"},
		{"[learn]\nrepo_notes = \"${RECALL_TEST_UNSET}/notes\"\n", "config.toml:2: learn.repo_notes \"${RECALL_TEST_UNSET}/notes\" reads $RECALL_TEST_UNSET"},
		{"[keep]\npublic = [\"$RECALL_TEST_SET/pub\"]\n", "config.toml:2: keep.public \"$RECALL_TEST_SET/pub\" reads $RECALL_TEST_SET; a path expands only a leading ~/ or $HOME/"},
		{"[keep]\npublic = [\"~/src/pub\", \"$HOME/go/src\", \"/srv/pub\"]\n[learn]\nrepo_notes = \"~/src/notes/repo-notes\"\n", ""},
	} {
		b := base(t)
		write(t, b, tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Settings("/home/you", "laptop-a")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: err = %v, want %q", tc.toml, err, tc.want)
		}
		if tc.want == "" && err == nil && !slices.Equal(s.Keep.Public, []string{"/home/you/src/pub", "/home/you/go/src", "/srv/pub"}) {
			t.Errorf("keep.public = %q", s.Keep.Public)
		}
	}
}

// RunSettings reads recur.env and the one job; the other keys and jobs
// don't stop it.
func TestRunSettingsReadsRecurAlone(t *testing.T) {
	b := base(t)
	write(t, b, "[keep]\npublic = [\"src/pub\"]\n\n[recur]\nenv = [\"PATH=/a\"]\n\n[recur.jobs.a]\nschedule = \"0 12 * * 1\"\ncommand = \"x\"\n\n[recur.jobs.b]\ncommand = \"y\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings("/home/you", "laptop-a"); err == nil {
		t.Fatal("Settings took a relative keep.public")
	}
	s, err := c.RunSettings("/home/you", "laptop-a", "a")
	if err != nil || !slices.Equal(s.Recur.Env, []string{"PATH=/a"}) || len(s.Recur.Jobs) != 1 || s.Recur.Jobs["a"].Command != "x" {
		t.Errorf("RunSettings(a) = %+v, %v; want recur.env and job a alone", s, err)
	}
	if _, err := c.RunSettings("/home/you", "laptop-a", "b"); err == nil || !strings.Contains(err.Error(), `job "b" has no schedule`) {
		t.Errorf("RunSettings(b) err = %v, want its missing schedule", err)
	}
}

// keep.public catches a repo notes directory a symlink puts under it.
func TestRepoNotesPublicSymlink(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "src", "dotfiles")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, "dotfiles")); err != nil {
		t.Fatal(err)
	}
	b := filepath.Join(t.TempDir(), "config.toml")
	write(t, b, "host = \"laptop-a\"\n[learn]\nrepo_notes = \"~/src/dotfiles/repo-notes\"\n[keep]\npublic = [\"~/dotfiles\"]\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings(home, "laptop-a"); err == nil || !strings.Contains(err.Error(), "is under keep.public") {
		t.Errorf("err = %v, want keep.public", err)
	}
}

func planKeys(plan []KV) string {
	var out []string
	for _, kv := range plan {
		out = append(out, kv.Key+"="+kv.Value)
	}
	return strings.Join(out, " ")
}

// A new machine's defaults: a local store, a local branch, no repos, and
// the weekly timer, which round-trip through Set and leave nothing to set.
func TestFresh(t *testing.T) {
	base := filepath.Join(t.TempDir(), "config.toml")
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	plan, notes := Fresh(c, DefaultAnswers(), "/usr/bin:/bin")
	want := `store.kind="fs" store.path="~/recall-store" learn.review="branch" learn.repos=[] ` +
		`recur.jobs.recall-sync.schedule="0 12 * * 1" recur.jobs.recall-sync.command="recall sync" recur.env=["PATH=/usr/bin:/bin"]`
	if got := planKeys(plan); got != want {
		t.Errorf("a new machine:\n got %s\nwant %s", got, want)
	}
	if len(notes) != 0 {
		t.Errorf("a new machine gets notes: %v", notes)
	}
	for _, kv := range plan {
		if strings.HasPrefix(kv.Key, "hooks.") || strings.Contains(kv.Key, "recall-map") {
			t.Errorf("plan sets %s", kv.Key)
		}
		if _, err := Set(base, kv.Key, kv.Value); err != nil {
			t.Fatal(err)
		}
	}
	if c, err = Load(base); err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil || s.Learn.Review != "branch" || s.Store.Path != "/home/you/recall-store" {
		t.Fatalf("settings after init = %+v, %v", s, err)
	}
	for _, step := range LoopSteps {
		if !s.Recur.JobRuns(step) {
			t.Errorf("the timer doesn't run %q", step)
		}
	}
	if plan, notes := Fresh(c, DefaultAnswers(), "/usr/bin:/bin"); len(plan) != 0 || len(notes) != 4 {
		t.Errorf("a second init would still set %s, or keeps %v", planKeys(plan), notes)
	}
}

// A key a file sets is kept and named; --reconfigure answers it again.
func TestFreshKeepsSetKeys(t *testing.T) {
	c := loadText(t, "[learn]\nreview = \"pr\"\nrepos = [\"~/src/a\"]\n")
	plan, notes := Fresh(c, DefaultAnswers(), "")
	if got := planKeys(plan); strings.Contains(got, "learn.") {
		t.Errorf("plan changes a set key: %s", got)
	}
	all := strings.Join(notes, "\n")
	for _, want := range []string{`learn.review = "pr", as configured`, `learn.repos = ["~/src/a"], as configured`} {
		if !strings.Contains(all, want) {
			t.Errorf("notes %v miss %q", notes, want)
		}
	}
	a := DefaultAnswers()
	a.Reconfigure = true
	plan, _ = Fresh(c, a, "")
	if got := planKeys(plan); !strings.Contains(got, `learn.review="branch"`) || !strings.Contains(got, "learn.repos=[]") {
		t.Errorf("reconfigure plan = %s", got)
	}
}

// A machine that doesn't propose sets no review or repos.
func TestFreshOneReducerPerStore(t *testing.T) {
	a := DefaultAnswers()
	a.Proposes = false
	plan, _ := Fresh(loadText(t, ""), a, "")
	got := planKeys(plan)
	if strings.Contains(got, "learn.") {
		t.Errorf("a machine that doesn't propose plans %s", got)
	}
	if !strings.Contains(got, "recur.jobs.recall-sync.command") {
		t.Errorf("its timer is missing: %s", got)
	}
}

// No timer when recur jobs already run every step this machine needs; a
// job that runs only some of them is replaced. No timer on a no.
func TestFreshTimer(t *testing.T) {
	all := "[recur.jobs.j]\nschedule = \"0 14 * * 1\"\ncommand = \"recall archive; recall observe; recall propose\"\n"
	plan, notes := Fresh(loadText(t, all), DefaultAnswers(), "/usr/bin")
	if got := planKeys(plan); strings.Contains(got, "recur.") {
		t.Errorf("every step run: plan = %s", got)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "no recall-sync job") {
		t.Errorf("every step run: notes = %v", notes)
	}
	a := DefaultAnswers()
	a.Proposes = false
	observer := "[recur.jobs.j]\nschedule = \"0 14 * * 1\"\ncommand = \"recall archive && recall observe\"\n"
	if plan, _ := Fresh(loadText(t, observer), a, "/usr/bin"); strings.Contains(planKeys(plan), "recur.") {
		t.Errorf("a machine that doesn't propose, every step it needs run: plan = %s", planKeys(plan))
	}
	for _, tc := range []struct{ name, toml string }{
		{"archive job", "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n"},
		{"observe job", "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall observe --idle 6h\"\n"},
		{"no propose", strings.Replace(observer, "recur.jobs.j", "recur.jobs.archive-chats", 1)},
	} {
		plan, _ := Fresh(loadText(t, tc.toml), DefaultAnswers(), "/usr/bin")
		got := planKeys(plan)
		if !strings.Contains(got, "recur.jobs.recall-sync.command") || !strings.Contains(got, "recur.jobs.archive-chats.enabled=false") {
			t.Errorf("%s: plan = %s", tc.name, got)
		}
	}
	plan, _ = Fresh(loadText(t, "[recur.jobs.j]\nschedule = \"0 14 * * 1\"\ncommand = \"backup-home\"\n"), DefaultAnswers(), "")
	if !strings.Contains(planKeys(plan), "recall-sync") {
		t.Errorf("an unrelated job blocks the timer: %s", planKeys(plan))
	}
	a = DefaultAnswers()
	a.Schedule = false
	if plan, _ := Fresh(loadText(t, ""), a, "/usr/bin"); strings.Contains(planKeys(plan), "recur.") {
		t.Errorf("no timer planned %s", planKeys(plan))
	}
	// Reconfigured to no, an existing timer turns off.
	a.Reconfigure = true
	c := loadText(t, "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n")
	if plan, _ := Fresh(c, a, ""); planKeys(plan) != `store.kind="fs" store.path="~/recall-store" learn.review="branch" learn.repos=[] recur.jobs.recall-sync.enabled=false` {
		t.Errorf("reconfigure no = %s", planKeys(plan))
	}
	// Reconfigured to no, an older step job turns off too.
	c = loadText(t, "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n"+
		"[recur.jobs.backup]\nschedule = \"0 1 * * *\"\ncommand = \"backup-home\"\n")
	plan, _ = Fresh(c, a, "")
	if got := planKeys(plan); !strings.Contains(got, "recur.jobs.archive-chats.enabled=false") || strings.Contains(got, "backup") || strings.Contains(got, "recall-sync") {
		t.Errorf("reconfigure no with an old step job = %s", got)
	}
	// Reconfigured to a no that keeps them, the step jobs stay.
	keep := a
	keep.KeepJobs = true
	plan, notes = Fresh(c, keep, "")
	if got := planKeys(plan); strings.Contains(got, "archive-chats") || !strings.Contains(strings.Join(notes, "\n"), "stay on: archive-chats") {
		t.Errorf("reconfigure no keeping jobs = %s, %v", got, notes)
	}
	// Reconfigured to no, jobs that run the whole loop stay, and only the timer turns off.
	loop := "[recur.jobs.j]\nschedule = \"0 14 * * 1\"\ncommand = \"recall archive; recall observe; recall propose\"\n"
	c = loadText(t, loop+"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\nenabled = false\n")
	plan, notes = Fresh(c, a, "")
	if got := planKeys(plan); strings.Contains(got, "recur.jobs.j") {
		t.Errorf("reconfigure no with loop jobs = %s", got)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "the recur jobs that already run every step this machine needs stay on") {
		t.Errorf("reconfigure no with loop jobs: notes = %v", notes)
	}
	c = loadText(t, loop+"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n")
	if got := planKeys(func() []KV { p, _ := Fresh(c, a, ""); return p }()); strings.Contains(got, "recur.jobs.j") || !strings.Contains(got, "recur.jobs.recall-sync.enabled=false") {
		t.Errorf("reconfigure no with loop jobs and the timer on = %s", got)
	}
	// The timer alone running the loop is not the machine's own jobs.
	c = loadText(t, "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n"+
		"[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n")
	if got := planKeys(func() []KV { p, _ := Fresh(c, a, ""); return p }()); !strings.Contains(got, "recur.jobs.archive-chats.enabled=false") || !strings.Contains(got, "recur.jobs.recall-sync.enabled=false") {
		t.Errorf("reconfigure no with the timer and a step job = %s", got)
	}
}

// Weekly is the timer's default, not a requirement: --reconfigure keeps a
// schedule a file sets without copying it, and an answer replaces it.
// A timer another file declares turns off the step jobs it replaces, as
// one init installs does; one that file turned off doesn't.
func TestFreshDeclaredTimerReplacesStepJobs(t *testing.T) {
	sync := "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall sync\"\n"
	step := "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n"
	plan, _ := Fresh(loadText(t, sync+step), DefaultAnswers(), "/usr/bin")
	if got := planKeys(plan); !strings.Contains(got, "recur.jobs.archive-chats.enabled=false") || strings.Contains(got, "recall-sync.enabled") {
		t.Errorf("declared timer: plan = %s", got)
	}
	plan, _ = Fresh(loadText(t, sync+"enabled = false\n"+step), DefaultAnswers(), "/usr/bin")
	if got := planKeys(plan); strings.Contains(got, "archive-chats") {
		t.Errorf("declared timer turned off: plan = %s", got)
	}
}

// A declared recall-sync whose command runs only some steps turns off
// only the jobs whose steps it runs.
func TestFreshCustomTimerKeepsOtherSteps(t *testing.T) {
	sync := "[recur.jobs.recall-sync]\nschedule = \"0 12 * * 1\"\ncommand = \"recall archive\"\n"
	jobs := "[recur.jobs.obs]\nschedule = \"0 9 * * *\"\ncommand = \"recall observe\"\n" +
		"[recur.jobs.arch]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive\"\n" +
		"[recur.jobs.both]\nschedule = \"0 9 * * 2\"\ncommand = \"recall archive; recall observe\"\n"
	plan, _ := Fresh(loadText(t, sync+jobs), DefaultAnswers(), "/usr/bin")
	got := planKeys(plan)
	if !strings.Contains(got, "recur.jobs.arch.enabled=false") || strings.Contains(got, "recur.jobs.obs.") || strings.Contains(got, "recur.jobs.both.") {
		t.Errorf("custom timer: plan = %s", got)
	}
}

func TestFreshTimerSchedule(t *testing.T) {
	a := DefaultAnswers()
	a.Reconfigure = true
	c := loadText(t, "[recur.jobs.recall-sync]\nschedule = \"0 9 * * *\"\ncommand = \"recall sync\"\n")
	for _, cron := range []string{"", "0 9 * * *"} {
		a.Cron = cron
		plan, notes := Fresh(c, a, "")
		if got := planKeys(plan); strings.Contains(got, "recur.jobs.recall-sync.schedule") {
			t.Errorf("cron %q copied the file's schedule: %s", cron, got)
		}
		if want := "the timer's schedule, `0 9 * * *`, as recur.jobs.recall-sync.schedule sets it; `recall sync` will archive, observe, and propose"; !slices.Contains(notes, want) {
			t.Errorf("cron %q notes = %q", cron, notes)
		}
	}
	a.Cron = "30 8 * * 1-5"
	plan, _ := Fresh(c, a, "")
	got := planKeys(plan)
	if !strings.Contains(got, `recur.jobs.recall-sync.schedule="30 8 * * 1-5"`) {
		t.Errorf("the answer didn't set the schedule: %s", got)
	}
	for _, kv := range plan {
		if kv.Key == "recur.jobs.recall-sync.schedule" && !strings.Contains(kv.Why, "on the cron schedule `30 8 * * 1-5`") {
			t.Errorf("why = %q", kv.Why)
		}
	}
}

// A Kiro-only machine gets the same plan as a Claude Code one, plus the
// pinned runner.
func TestFreshWithoutClaude(t *testing.T) {
	kiro, _ := Fresh(loadText(t, "[harness.claude]\nenabled = false\n\n[harness.kiro]\n"), DefaultAnswers(), "/usr/bin:/bin")
	claude, _ := Fresh(loadText(t, ""), DefaultAnswers(), "/usr/bin:/bin")
	if got, want := planKeys(kiro), `learn.runner="kiro" `+planKeys(claude); got != want || !strings.Contains(got, "recall-sync") {
		t.Errorf("Kiro-only plan = %s\nClaude plan    = %s", got, want)
	}
}

// A detected harness turns on, unless a file turned it off.
func TestFreshDetectedHarness(t *testing.T) {
	a := DefaultAnswers()
	a.Detected = []string{HarnessClaude, HarnessKiro}
	plan, _ := Fresh(loadText(t, ""), a, "")
	if got := planKeys(plan); !strings.HasPrefix(got, "harness.kiro.enabled=true ") || strings.Contains(got, "harness.claude") {
		t.Errorf("plan = %s", got)
	}
	plan, notes := Fresh(loadText(t, "[harness.kiro]\nenabled = false\n"), a, "")
	if strings.Contains(planKeys(plan), "harness.") || !strings.Contains(strings.Join(notes, " "), "harness.kiro.enabled = false") {
		t.Errorf("plan %s, notes %v", planKeys(plan), notes)
	}
}

// A machine an older init left with [hooks] gets the same plan as one
// without: the removed keys are ignored.
func TestFreshIgnoresLeftoverHooks(t *testing.T) {
	base := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(base, []byte("[hooks]\nmap = true\narchive = true\nlearn_every = 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := Fresh(c, DefaultAnswers(), "")
	fresh, _ := Fresh(loadText(t, ""), DefaultAnswers(), "")
	if got, want := planKeys(old), planKeys(fresh); got != want {
		t.Errorf("plan with [hooks] = %s\nwant %s", got, want)
	}
}

// A set store stays unless question 1 chose another kind.
func TestFreshKeepsConfiguredStore(t *testing.T) {
	c := loadText(t, "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-123456789012-us-west-2-an\"\n")
	a := DefaultAnswers()
	a.Reconfigure, a.Store = true, ""
	plan, notes := Fresh(c, a, "")
	if got := planKeys(plan); strings.Contains(got, "store.") {
		t.Errorf("reconfigure keeping the store plans %s", got)
	}
	if !strings.Contains(strings.Join(notes, "\n"), `store.kind = "s3", as configured`) {
		t.Errorf("notes = %v", notes)
	}
	a.Store = "fs"
	if got := planKeys(func() []KV { p, _ := Fresh(c, a, ""); return p }()); !strings.HasPrefix(got, `store.kind="fs" store.path="~/recall-store"`) {
		t.Errorf("choosing a local store plans %s", got)
	}
	// A local store already set is left alone by the same answer.
	if p, _ := Fresh(loadText(t, "[store]\nkind = \"fs\"\npath = \"~/s\"\n"), a, ""); strings.Contains(planKeys(p), "store.") {
		t.Errorf("same answer plans %s", planKeys(p))
	}
}

// A yes on reconfigure turns off each old job that runs a step, so no step
// has two jobs.
func TestFreshReconfigureReplacesStepJobs(t *testing.T) {
	c := loadText(t, "[recur.jobs.recall-map]\nschedule = \"0 */6 * * *\"\ncommand = \"recall observe --idle 6h\"\n"+
		"[recur.jobs.backup]\nschedule = \"0 1 * * *\"\ncommand = \"backup-home\"\n")
	a := DefaultAnswers()
	a.Reconfigure = true
	plan, _ := Fresh(c, a, "")
	got := planKeys(plan)
	if !strings.Contains(got, "recur.jobs.recall-map.enabled=false") || strings.Contains(got, "backup") || !strings.Contains(got, "recall-sync.command") {
		t.Errorf("plan = %s", got)
	}
	s, err := c.With(plan).Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range LoopSteps {
		n := 0
		for _, j := range s.Recur.Jobs {
			if RunsStep(j.Command, step) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d jobs run %q: %v", n, step, s.Recur.Jobs)
		}
	}
}

// Reconfigure sets recur.env's PATH and keeps every other entry.
func TestFreshKeepsRecurEnv(t *testing.T) {
	c := loadText(t, "[recur]\nenv = [\"PATH=/usr/bin\", \"AWS_PROFILE=p\"]\n")
	a := DefaultAnswers()
	a.Reconfigure = true
	plan, _ := Fresh(c, a, "/opt/bin:/usr/bin")
	if got := planKeys(plan); !strings.Contains(got, `recur.env=["PATH=/opt/bin:/usr/bin", "AWS_PROFILE=p"]`) {
		t.Errorf("plan = %s", got)
	}
	c = loadText(t, "[recur]\nenv = [\"AWS_PROFILE=p\"]\n")
	if p, _ := Fresh(c, a, "/opt/bin"); !strings.Contains(planKeys(p), `recur.env=["AWS_PROFILE=p", "PATH=/opt/bin"]`) {
		t.Errorf("plan = %s", planKeys(p))
	}
}

// The --advanced answers each set their key after the plain plan, and
// leave a key a file sets alone.
func TestFreshAdvanced(t *testing.T) {
	a := DefaultAnswers()
	a.Detected = []string{HarnessClaude, HarnessKiro}
	a.Off = []string{HarnessClaude}
	a.Credentials = []string{"recall-github-app", "token"}
	a.Assignees = []string{"you"}
	a.RedactOff = true
	a.Models = map[string]string{"observe": "haiku", "propose": "opus"}
	a.Efforts = map[string]string{"apply": "low"}
	a.Check = "gitleaks stdin --redact --no-banner"
	plan, _ := Fresh(loadText(t, ""), a, "")
	got := planKeys(plan)
	want := `harness.claude.enabled=false harness.kiro.enabled=true learn.runner="kiro" store.kind="fs" store.path="~/recall-store" learn.review="branch" learn.repos=[] ` +
		`recur.jobs.recall-sync.schedule="0 12 * * 1" recur.jobs.recall-sync.command="recall sync" ` +
		`review.credentials.command=["recall-github-app", "token"] review.assignees=["you"] archive-chats.redact=false ` +
		`learn.observe_model="haiku" learn.propose_model="opus" learn.apply_effort="low" learn.check="gitleaks stdin --redact --no-banner"`
	if got != want {
		t.Errorf("plan:\n got %s\nwant %s", got, want)
	}
	for _, kv := range plan {
		if kv.Why == "" {
			t.Errorf("%s has no why", kv.Key)
		}
	}
	s, err := loadText(t, "").With(plan).Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, on := s.Harnesses[HarnessClaude]; on || s.Archive.Redact || s.Learn.Runner != HarnessKiro {
		t.Errorf("claude on %v, redact %v, runner %q", on, s.Archive.Redact, s.Learn.Runner)
	}

	// A detected harness turned off isn't turned on, and set keys stay.
	a = DefaultAnswers()
	a.Detected = []string{HarnessKiro}
	a.Off = []string{HarnessKiro}
	a.Assignees = []string{"other"}
	a.Models = map[string]string{"observe": "haiku"}
	plan, notes := Fresh(loadText(t, "[review]\nassignees = [\"you\"]\n[learn]\nobserve_model = \"sonnet\"\n"), a, "")
	got = planKeys(plan)
	if !strings.HasPrefix(got, "harness.kiro.enabled=false ") || strings.Contains(got, "assignees") || strings.Contains(got, "observe_model") {
		t.Errorf("plan = %s", got)
	}
	if all := strings.Join(notes, "\n"); !strings.Contains(all, `review.assignees = ["you"], as configured`) || !strings.Contains(all, `learn.observe_model = "sonnet", as configured`) {
		t.Errorf("notes = %v", notes)
	}
}

// Under reconfigure, keeping on an agent a file turned off turns it on.
func TestFreshAdvancedTurnsAgentBackOn(t *testing.T) {
	c := loadText(t, "[harness.kiro]\nenabled = false\n")
	a := DefaultAnswers()
	a.Detected, a.On = []string{HarnessKiro}, []string{HarnessKiro}
	if plan, _ := Fresh(c, a, ""); strings.Contains(planKeys(plan), "harness.") {
		t.Errorf("without reconfigure: %s", planKeys(plan))
	}
	a.Reconfigure = true
	if plan, _ := Fresh(c, a, ""); !strings.HasPrefix(planKeys(plan), "harness.kiro.enabled=true ") {
		t.Errorf("reconfigure: %s", planKeys(plan))
	}
}

// recur.env's PATH keeps init's absolute entries in order, and drops empty,
// relative, and temporary ones.
func TestCleanRecurPath(t *testing.T) {
	tmp := filepath.Join(os.TempDir(), "fake-bin")
	sep := string(os.PathListSeparator)
	in := strings.Join([]string{"/usr/local/bin", "", ".", "bin", tmp, "/usr/bin", "./x", os.TempDir(), "/opt/bin"}, sep)
	if got, want := cleanRecurPath(in), strings.Join([]string{"/usr/local/bin", "/usr/bin", "/opt/bin"}, sep); got != want {
		t.Errorf("cleanRecurPath = %q, want %q", got, want)
	}
}

// A warning's value is the one its own file sets.
func TestWarningValueIsItsFiles(t *testing.T) {
	b := base(t)
	write(t, b, "[learn]\nmap_model = \"haiku\"\n")
	drop := filepath.Join(filepath.Dir(b), "config.d", "10.toml")
	write(t, drop, "[learn]\nmap_model = \"opus\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	ws := c.Warnings()
	if len(ws) != 1 || ws[0].Origin.File != drop || ws[0].Value != "opus" {
		t.Fatalf("warnings = %v, value %v", ws, ws[0].Value)
	}
	if err := os.Remove(drop); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(b); err != nil {
		t.Fatal(err)
	}
	if ws := c.Warnings(); len(ws) != 1 || ws[0].Origin.File != b || ws[0].Value != "haiku" {
		t.Errorf("warnings = %v", ws)
	}
}

// On a shared store the loop also uploads, which only `recall sync` runs,
// so step jobs without it don't skip the timer; on fs they do.
func TestFreshTimerSharedStore(t *testing.T) {
	steps := "[recur.jobs.archive-chats]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive-chats run\"\n" +
		"[recur.jobs.learn]\nschedule = \"0 10 * * 1\"\ncommand = \"recall learn map && recall learn run\"\n"
	s3 := "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"example-bucket\"\n"
	keep := DefaultAnswers()
	keep.Store = ""
	plan, _ := Fresh(loadText(t, s3+steps), keep, "/usr/bin")
	got := planKeys(plan)
	for _, want := range []string{"recur.jobs.recall-sync.command", "recur.jobs.archive-chats.enabled=false", "recur.jobs.learn.enabled=false"} {
		if !strings.Contains(got, want) {
			t.Errorf("s3 step jobs: plan misses %s: %s", want, got)
		}
	}
	a := DefaultAnswers()
	a.Store = "s3"
	if got := planKeys(func() []KV { p, _ := Fresh(loadText(t, steps), a, "/usr/bin"); return p }()); !strings.Contains(got, "recur.jobs.recall-sync.command") {
		t.Errorf("s3 answered, step jobs: plan = %s", got)
	}
	plan, notes := Fresh(loadText(t, steps), keep, "/usr/bin")
	if got := planKeys(plan); strings.Contains(got, "recur.") || !strings.Contains(strings.Join(notes, "\n"), "no recall-sync job") {
		t.Errorf("fs step jobs: plan = %s, notes = %v", got, notes)
	}
}

func TestRunsLoopSharedStore(t *testing.T) {
	steps := RecurSettings{Jobs: map[string]Job{
		"archive-chats": {Command: "recall archive-chats run"},
		"learn":         {Command: "recall learn map; recall learn run"},
	}}
	if !steps.RunsLoop(true, false) || steps.RunsLoop(true, true) || steps.OwnJobsRunLoop(true, true) {
		t.Errorf("step jobs: fs %v, shared %v", steps.RunsLoop(true, false), steps.RunsLoop(true, true))
	}
	sync := RecurSettings{Jobs: map[string]Job{SyncJob: {Command: SyncCommand}}}
	if !sync.RunsLoop(true, true) || sync.OwnJobsRunLoop(true, true) {
		t.Errorf("sync job on a shared store doesn't run the loop")
	}
	for _, cmd := range []string{"recall observe", "recall archive", "recall propose", "recall learn run"} {
		if RunsStep(cmd, UploadStep) {
			t.Errorf("%q runs the upload", cmd)
		}
	}
	if SharedStore("fs") || SharedStore("") || !SharedStore("s3") {
		t.Error("SharedStore")
	}
}

// Patterns is the schema's patterns, in order.
func TestPatterns(t *testing.T) {
	p := Patterns()
	if len(p) != len(schema) {
		t.Fatalf("Patterns has %d keys, the schema %d", len(p), len(schema))
	}
	for i, k := range schema {
		if p[i] != k.pattern {
			t.Errorf("Patterns[%d] = %s, want %s", i, p[i], k.pattern)
		}
	}
}

func TestSetRefusesWrongType(t *testing.T) {
	b := base(t)
	target, err := Set(b, "learn.retire_days", "8")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(target)
	_, err = Set(b, "learn.retire_days", "abc")
	var te *TypeError
	if !errors.As(err, &te) || te.Key != "learn.retire_days" {
		t.Errorf("retire_days abc: err = %v, want a TypeError", err)
	}
	if now, _ := os.ReadFile(target); string(now) != string(before) {
		t.Errorf("drop-in changed:\n%s", now)
	}
	for _, kv := range [][2]string{{"learn.check", `["go","test"]`}, {"review.credentials.timeout", "30"}, {"harness.work.import.timeout", "600"}} {
		if _, err := Set(b, kv[0], kv[1]); !errors.As(err, &te) || te.Key != kv[0] {
			t.Errorf("%s %s: err = %v, want a TypeError", kv[0], kv[1], err)
		}
	}
	if _, err := Set(b, "review.credentials.timeout", "30"); err == nil || !strings.Contains(err.Error(), `review.credentials.timeout wants a duration string like "30s", got int64`) {
		t.Errorf("timeout 30: err = %v", err)
	}
	if now, _ := os.ReadFile(target); string(now) != string(before) {
		t.Errorf("drop-in changed by a refused set:\n%s", now)
	}
	if _, err := Set(b, "host", "12345"); err != nil {
		t.Errorf("host 12345: %v", err)
	}
	if c, err := Load(b); err != nil {
		t.Fatal(err)
	} else if v, _ := c.Get("host"); v != "12345" {
		t.Errorf("host = %#v, want the string 12345", v)
	}
	if _, err := Set(b, "store.kind", `"s3"`); err != nil {
		t.Errorf("store.kind s3 with no bucket: %v", err)
	}
}

func TestSetAllWritesOnce(t *testing.T) {
	b := base(t)
	target, err := SetAll(b, []KV{{Key: "store.kind", Value: `"s3"`}, {Key: "store.s3.bucket", Value: `"b"`}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings("", "")
	if err != nil || s.Store.Kind != "s3" || s.Store.S3.Bucket != "b" {
		t.Errorf("settings = %+v, %v", s, err)
	}
	if _, err := os.Stat(target + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temp file left: %v", err)
	}
}

func TestSetKeepsLinkAndMode(t *testing.T) {
	b := base(t)
	d := filepath.Join(filepath.Dir(b), "config.d")
	real := filepath.Join(t.TempDir(), "set.toml")
	write(t, real, "host = \"laptop-a\"\n")
	if err := os.Chmod(real, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, SetFile)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Set(b, "learn.retire_days", "8"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("drop-in is no longer a link: %v", err)
	}
	fi, err := os.Stat(real)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("target mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	if data, _ := os.ReadFile(real); !strings.Contains(string(data), "retire_days = 8") {
		t.Errorf("target:\n%s", data)
	}
}

func TestSetWritesThroughDanglingLink(t *testing.T) {
	b := base(t)
	d := filepath.Join(filepath.Dir(b), "config.d")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(t.TempDir(), "set.toml")
	link := filepath.Join(d, SetFile)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Set(b, "learn.retire_days", "8"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("drop-in is no longer a link: %v", err)
	}
	if data, _ := os.ReadFile(real); !strings.Contains(string(data), "retire_days = 8") {
		t.Errorf("target:\n%s", data)
	}
}

func TestReviewRepos(t *testing.T) {
	settings := func(text string) (*Settings, error) { return loadText(t, text).Settings("/home/you", "laptop-a") }
	s, err := settings("[review.repos.dotfiles]\npath = \"~\"\ngit_dir = \"~/.dotfiles\"\n\n[review.repos.empty]\n" +
		"[review.repos.notes]\npath = \"~/notes\"\n[review.repos.app]\npath = \"~/app/\"\ngit_dir = \"~/app/.git/\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Review.Repos["dotfiles"]; len(s.Review.Repos) != 3 || got != (ReviewRepo{Path: "/home/you", GitDir: "/home/you/.dotfiles"}) {
		t.Errorf("repos = %+v", s.Review.Repos)
	}
	for name, want := range map[string]bool{"dotfiles": true, "notes": false, "app": false} {
		if got := s.Review.Repos[name].Separate(); got != want {
			t.Errorf("%s: separate = %v, want %v", name, got, want)
		}
	}
	for text, want := range map[string]string{
		"[review.repos.a]\npath = \"src\"\n":                     "2: review.repos.a.path \"src\" isn't an absolute path or one under ~",
		"[review.repos.a]\ngit_dir = \"~/.a\"\n":                 "2: review.repos.a.git_dir says where a checkout's git directory is, but not which checkout; set review.repos.a.path too",
		"[review.repos.a]\npath = \"src\"\ngit_dir = \"~/.a\"\n": "2: review.repos.a.path \"src\" isn't an absolute path or one under ~",
		"[review.repos.a]\npath = \"~\"\ngit_dir = \".a\"\n":     "3: review.repos.a.git_dir \".a\" isn't an absolute path or one under ~",
		"[review.repos.a]\npath = \"~\"\ngit_dir = \"~/.a\"\n[review.repos.b]\npath = \"/home/you/\"\ngit_dir = \"~/.b\"\n": "5: review.repos.b.path names the same directory as review.repos.a.path",
	} {
		if _, err := settings(text); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", text, err, want)
		}
	}
}

// Set takes the two keys in either order; only a git_dir with no
// path leaves a config that says what is missing.
func TestSetReviewRepos(t *testing.T) {
	const tree, dir = "review.repos.dotfiles.path", "review.repos.dotfiles.git_dir"
	for _, order := range [][]string{{tree, dir}, {dir, tree}} {
		b := base(t)
		for i, key := range order {
			value := map[string]string{tree: "~", dir: "~/.dotfiles"}[key]
			if _, err := Set(b, key, value); err != nil {
				t.Fatal(err)
			}
			c, err := Load(b)
			if err != nil {
				t.Fatal(err)
			}
			if v, _ := c.Get(key); v != value {
				t.Errorf("%s = %v, want %s", key, v, value)
			}
			_, err = c.Settings("/home/you", "laptop-a")
			if lone := i == 0 && key == dir; lone != (err != nil) || (lone && !strings.Contains(err.Error(), "set "+tree+" too")) {
				t.Errorf("%v after %s: %v", order, key, err)
			}
		}
	}
}

// handDecoded are the rows decoded by hand rather than through a field.
var handDecoded = []string{
	"harness.*.source", "harness.*.enabled", "harness.*.format", "harness.*.import.command", "harness.*.import.timeout",
	"recur.env", "recur.jobs.*.schedule", "recur.jobs.*.command", "recur.jobs.*.enabled",
	"learn.targets", "learn.repos", "learn.evidence", "lint.ignore", "keep.targets", "keep.public",
	"review.assignees", "review.credentials.command", "review.credentials.timeout",
	"review.repos.*.path", "review.repos.*.git_dir", "extensions.*",
}

// Every row decodes: a scalar into its field, any other by hand.
func TestSchemaRowsDecode(t *testing.T) {
	for _, k := range schema {
		if k.field == nil {
			if !slices.Contains(handDecoded, k.pattern) {
				t.Errorf("%s has no field and isn't in handDecoded", k.pattern)
			}
			continue
		}
		if slices.Contains(handDecoded, k.pattern) {
			t.Errorf("%s has a field and is in handDecoded", k.pattern)
		}
		defaults, err := loadText(t, "").Settings("/home/you", "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		var want any
		var text string
		switch dst := k.field(defaults).(type) {
		case *int:
			want, text = *dst+1, strconv.Itoa(*dst+1)
		case *bool:
			want, text = !*dst, strconv.FormatBool(!*dst)
		case *string:
			v := "/tmp/v"
			switch k.pattern {
			case "store.kind":
				v = "fs"
			case "learn.runner":
				v = KnownHarnesses[0]
			case "learn.review":
				v = "branch"
			case "host":
				v = "laptop-b"
			case "learn.observe_effort", "learn.propose_effort", "learn.apply_effort":
				v = Efforts(defaults.Learn.Runner)[0]
			}
			want, text = v, strconv.Quote(v)
		default:
			t.Fatalf("%s: field is %T", k.pattern, dst)
		}
		segs := strings.Split(k.pattern, ".")
		doc := segs[len(segs)-1] + " = " + text + "\n"
		if len(segs) > 1 {
			doc = "[" + strings.Join(segs[:len(segs)-1], ".") + "]\n" + doc
		}
		s, err := loadText(t, doc).Settings("/home/you", "laptop-a")
		if err != nil {
			t.Errorf("%s: %v", k.pattern, err)
			continue
		}
		if got := reflect.ValueOf(k.field(s)).Elem().Interface(); got != want {
			t.Errorf("%s = %v, want %v", k.pattern, got, want)
		}
	}
}

// checkKinds reports a wrong-typed key that Settings would reach only
// after a cross-key problem.
func TestCheckKindsPastCrossKeyProblem(t *testing.T) {
	c := loadText(t, "[store]\nkind = \"s3\"\n[review]\nassignees = \"you\"\n")
	if _, err := c.Settings("", ""); err == nil || !strings.Contains(err.Error(), "store.s3.bucket is unset") {
		t.Errorf("Settings: %v, want the bucket problem", err)
	}
	var te *TypeError
	if err := c.checkKinds(); !errors.As(err, &te) || te.Key != "review.assignees" || te.Want != "an array of strings: the logins to assign" {
		t.Errorf("checkKinds: %v", err)
	}
	if err := loadText(t, "[extensions]\nkeep = [1]\n").checkKinds(); err == nil || !strings.Contains(err.Error(), "extensions.keep wants an array of file paths, got int64") {
		t.Errorf("element: %v", err)
	}
}

// Each hand-decoded row's decoder refuses a wrong-typed value with the
// phrase checkKinds gives.
func TestHandDecodedKinds(t *testing.T) {
	const events = "[harness.work]\nformat = \"events\"\nsource = \"/tmp/s\"\n[harness.work.import]\n"
	docs := map[string]string{
		"harness.*.source":           "[harness.work]\nsource = 1\n",
		"harness.*.enabled":          "[harness.work]\nenabled = \"yes\"\n",
		"harness.*.format":           "[harness.work]\nformat = 1\n",
		"harness.*.import.command":   events + "command = \"x\"\n",
		"harness.*.import.timeout":   events + "command = [\"x\"]\ntimeout = 600\n",
		"recur.env":                  "[recur]\nenv = \"A=1\"\n",
		"recur.jobs.*.schedule":      "[recur.jobs.j]\nschedule = 1\ncommand = \"x\"\n",
		"recur.jobs.*.command":       "[recur.jobs.j]\nschedule = \"@daily\"\ncommand = [\"x\"]\n",
		"recur.jobs.*.enabled":       "[recur.jobs.j]\nschedule = \"@daily\"\ncommand = \"x\"\nenabled = \"no\"\n",
		"learn.targets":              "[learn]\ntargets = \"x\"\n",
		"learn.repos":                "[learn]\nrepos = \"x\"\n",
		"learn.evidence":             "[learn]\nevidence = \"github\"\n",
		"lint.ignore":                "[lint]\nignore = \"x\"\n",
		"keep.targets":               "[keep]\ntargets = \"x\"\n",
		"keep.public":                "[keep]\npublic = \"x\"\n",
		"review.assignees":           "[review]\nassignees = \"you\"\n",
		"review.credentials.command": "[review.credentials]\ncommand = \"x\"\n",
		"review.credentials.timeout": "[review.credentials]\ntimeout = 30\n",
		"review.repos.*.path":        "[review.repos.r]\npath = 1\ngit_dir = \"~/.r\"\n",
		"review.repos.*.git_dir":     "[review.repos.r]\npath = \"~\"\ngit_dir = [\"~/.r\"]\n",
		"extensions.*":               "[extensions]\nkeep = \"x\"\n",
	}
	for _, p := range handDecoded {
		doc, ok := docs[p]
		if !ok {
			t.Errorf("%s: no case", p)
			continue
		}
		c := loadText(t, doc)
		var fromKinds, fromSettings *TypeError
		if err := c.checkKinds(); !errors.As(err, &fromKinds) {
			t.Errorf("%s: checkKinds = %v, want a TypeError", p, err)
			continue
		}
		if _, err := c.Settings("/home/you", "laptop-a"); !errors.As(err, &fromSettings) {
			t.Errorf("%s: Settings = %v, want a TypeError", p, err)
			continue
		}
		if !matches(p, fromKinds.Key) || fromSettings.Key != fromKinds.Key || fromSettings.Want != fromKinds.Want {
			t.Errorf("%s: Settings says %s wants %q, checkKinds %s wants %q", p, fromSettings.Key, fromSettings.Want, fromKinds.Key, fromKinds.Want)
		}
	}
}

// A host that can't be one segment of a store key is refused.
func TestHostMustBeOneKeySegment(t *testing.T) {
	for _, h := range []string{"", "a/b", `a\b`, "..", ".", "a\tb"} {
		b := base(t)
		write(t, b, fmt.Sprintf("host = %q\n", h))
		c, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Settings("/home/you", "laptop-a"); err == nil || !strings.Contains(err.Error(), "config.toml:1: host") {
			t.Errorf("host = %q: err = %v, want a refusal naming the key and line", h, err)
		}
	}
	b := base(t)
	write(t, b, "host = \"laptop-a.example.com\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings("/home/you", "x"); err != nil {
		t.Errorf("host with dots: %v", err)
	}
}

// A quoted name that spells a known key is one name, not that key: it
// warns at its own line and is dropped, and the key itself keeps its value
// and origin.
func TestQuotedDottedKnownKeyWarns(t *testing.T) {
	b := base(t)
	write(t, b, "\"store.kind\" = \"s3\"\n\n[\"harness.kiro\"]\n\n[store.s3]\nbucket = \"b\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	ws := c.Warnings()
	if len(ws) != 2 || ws[0].Key != "store.kind" || ws[0].Origin.Line != 1 || ws[1].Key != "harness.kiro" || !ws[1].Table() || ws[1].Origin.Line != 3 {
		t.Errorf("warnings = %v, want the quoted key on line 1 and the quoted table on line 3", ws)
	}
	if len(ws) > 0 && !strings.Contains(ws[0].String(), "without quotes") {
		t.Errorf("warning %q doesn't say to drop the quotes", ws[0])
	}
	if got := c.Leaves(); !slices.Equal(got, []string{"store.s3.bucket"}) {
		t.Errorf("leaves = %v, want only store.s3.bucket", got)
	}
	// One that spells no key is only unknown.
	write(t, b, "\"foo.bar\" = 1\n")
	if c, err := Load(b); err != nil || len(c.Warnings()) != 1 || !strings.Contains(c.Warnings()[0].String(), "unknown key") {
		t.Errorf("a quoted name that spells no key: %v, %v", err, c.Warnings())
	}
	write(t, b, "\"store.kind\" = \"s3\"\n\n[\"harness.kiro\"]\n\n[store.s3]\nbucket = \"b\"\n")
	s, err := c.Settings("/home/you", "laptop-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, on := s.Harnesses["kiro"]; on || s.Store.Kind != "fs" {
		t.Errorf("store.kind = %q, kiro on = %v; want neither quoted name read", s.Store.Kind, on)
	}

	// Both forms in one file, in either order: each keeps its own line.
	for _, doc := range []string{
		"\"store.kind\" = \"s3\"\n\n[store]\nkind = \"fs\"\n\n[harness.kiro]\nenabled = false\n\n[\"harness.kiro\"]\n",
		"store.kind = \"fs\"\n\"store.kind\" = \"s3\"\n\n[\"harness.kiro\"]\n\n[harness.kiro]\nenabled = false\n",
	} {
		write(t, b, doc)
		if c, err = Load(b); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(doc, "\n")
		lineOf := func(text string) int { return slices.Index(lines, text) + 1 }
		if v, _ := c.Get("store.kind"); v != "fs" || !slices.Contains(c.Leaves(), "store.kind") {
			t.Errorf("store.kind = %v, leaves = %v; want the real key kept", v, c.Leaves())
		}
		real := max(lineOf(`kind = "fs"`), lineOf(`store.kind = "fs"`))
		if o, _ := c.Origin("store.kind"); o.Line != real {
			t.Errorf("store.kind origin line %d, want %d", o.Line, real)
		}
		if o, _ := c.TableOrigin("harness.kiro"); o.Line != lineOf("[harness.kiro]") {
			t.Errorf("harness.kiro table line %d, want %d", o.Line, lineOf("[harness.kiro]"))
		}
		got := map[string]int{}
		for _, w := range c.Warnings() {
			got[w.Key] = w.Origin.Line
		}
		if want := map[string]int{"store.kind": lineOf(`"store.kind" = "s3"`), "harness.kiro": lineOf(`["harness.kiro"]`)}; !maps.Equal(got, want) {
			t.Errorf("warning lines = %v, want %v\n%s", got, want, doc)
		}
	}
}
