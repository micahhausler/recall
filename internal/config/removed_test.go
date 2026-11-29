package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Each constant-now key loads, is ignored, and warns with what replaced it.
func TestRemovedConstantKeysWarn(t *testing.T) {
	for key, tc := range map[string]struct{ toml, want string }{
		"learn.ledger":                 {"[learn]\nledger = \"/l.json\"\n", `"learn.ledger" was removed in v0.5.0, ignored; the rule ledger is always ~/.local/state/recall/ledger.json`},
		"learn.candidates":             {"[learn]\ncandidates = \"/c.json\"\n", `"learn.candidates" was removed in v0.5.0, ignored; the candidate ledger is always ~/.local/state/recall/learn/candidates.json`},
		"recur.prefix":                 {"[recur]\nprefix = \"my.jobs\"\n", `"recur.prefix" was removed in v0.5.0, ignored; the scheduler marker is fixed at recall.recur`},
		"archive-chats.price_per_gb":   {"[archive-chats]\nprice_per_gb = 0.05\n", `"archive-chats.price_per_gb" was removed in v0.5.0, ignored; the estimate always uses S3 Standard's $0.023/GB-month`},
		"learn.require_owner_evidence": {"[learn]\nrequire_owner_evidence = false\n", `"learn.require_owner_evidence" was removed in v0.5.0, ignored; the owner-evidence check is always on`},
		"learn.window_days":            {"[learn]\nwindow_days = 365\n", `"learn.window_days" was removed in v0.5.0, ignored; pass recall propose --window, like --window 365d`},
		"archive-chats.lookback":       {"[archive-chats]\nlookback = 8\n", `"archive-chats.lookback" was removed in v0.5.0, ignored; each archive run checks 4 weeks; pass recall archive --lookback N`},
		"store.s3.bucket_prefix":       {"[store.s3]\nbucket_prefix = \"chat-archive\"\n", `"store.s3.bucket_prefix" was removed in v0.5.0, ignored; set the full name in store.s3.bucket`},
		"store.s3.retention_days":      {"[store.s3]\nretention_days = 3650\n", `"store.s3.retention_days" was removed in v0.5.0, ignored; recall sets no lifecycle rule; delete the key`},
		"hooks.map":                    {"[hooks]\nmap = true\n", `"hooks.map" was removed in v0.5.0, ignored; the session-end hook is gone, and the recall sync timer runs the loop`},
		"hooks.archive":                {"[hooks]\narchive = true\n", `"hooks.archive" was removed in v0.5.0, ignored; the session-end hook is gone`},
		"hooks.learn_every":            {"[hooks]\nlearn_every = 7\n", `"hooks.learn_every" was removed in v0.5.0, ignored; the session-end hook is gone`},
		"extensions.archive-chats":     {"[extensions]\narchive-chats = [\"/a.md\"]\n", `"extensions.archive-chats" was removed in v0.5.0, ignored; the archive-chats skill is gone, and recall sync keeps the archive current`},
		"learn.map_model":              {"[learn]\nmap_model = \"haiku\"\n", `"learn.map_model" was renamed to "learn.observe_model" in v0.5.0, ignored; recall config set learn.observe_model haiku, and delete the key`},
		"learn.map_effort":             {"[learn]\nmap_effort = \"high\"\n", `"learn.map_effort" was renamed to "learn.observe_effort" in v0.5.0, ignored; recall config set learn.observe_effort high,`},
		"learn.map_workers":            {"[learn]\nmap_workers = 2\n", `"learn.map_workers" was renamed to "learn.observe_workers" in v0.5.0, ignored; recall config set learn.observe_workers 2,`},
		"learn.reduce_model":           {"[learn]\nreduce_model = \"opus\"\n", `"learn.reduce_model" was renamed to "learn.propose_model" in v0.5.0, ignored; recall config set learn.propose_model opus,`},
		"learn.reduce_effort":          {"[learn]\nreduce_effort = \"high\"\n", `"learn.reduce_effort" was renamed to "learn.propose_effort" in v0.5.0, ignored; recall config set learn.propose_effort high,`},
	} {
		b := base(t)
		write(t, b, "host = \"laptop-a\"\n"+tc.toml)
		c, err := Load(b)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if _, ok := c.Get(key); ok {
			t.Errorf("%s: Get still finds the ignored key", key)
		}
		ws := c.Warnings()
		if len(ws) != 1 {
			t.Fatalf("%s: warnings = %v, want one", key, ws)
		}
		if want := "config.toml:3: " + tc.want; !strings.Contains(ws[0].String(), want) {
			t.Errorf("%s: warning %q doesn't mention %s", key, ws[0], want)
		}
		if _, err := c.Settings("/home/you", "laptop-a"); err != nil {
			t.Errorf("%s: settings: %v", key, err)
		}
	}
}

// Every row names the release that dropped its key.
func TestRemovedKeysNameTheirRelease(t *testing.T) {
	for _, r := range removedKeys {
		if !isRelease(r.since) {
			t.Errorf("%s: since = %q, want a release like 0.5.0", r.pattern, r.since)
		}
	}
}

// isRelease reports whether v is X.Y.Z.
func isRelease(v string) bool {
	ps := strings.Split(v, ".")
	if len(ps) != 3 {
		return false
	}
	for _, p := range ps {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || strconv.Itoa(n) != p {
			return false
		}
	}
	return true
}

// recall config set of a renamed key names the release and the new name.
func TestSetRenamedKeyNamesRelease(t *testing.T) {
	b := base(t)
	_, err := Set(b, "learn.map_model", "haiku")
	want := `"learn.map_model" was renamed to "learn.observe_model" in v0.5.0; recall config set learn.observe_model <value>, and delete the key`
	if err == nil || err.Error() != want {
		t.Errorf("set = %v, want %s", err, want)
	}
}

// A custom recur.prefix strands its old jobs, so the warning prints the cleanup.
func TestRemovedRecurPrefixPrintsCleanup(t *testing.T) {
	b := base(t)
	write(t, b, "[recur]\nprefix = \"my.jobs\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	ws := c.Warnings()
	if len(ws) != 1 || !strings.Contains(ws[0].String(), recurPrefixCleanup("my.jobs", runtime.GOOS)) {
		t.Errorf("warnings = %v, want the cleanup for my.jobs", ws)
	}
	for goos, want := range map[string]string{
		"linux":  `b=$(mktemp) && crontab -l > "$b" && awk -v p='my.jobs' '` + cronBlockDrop + `' "$b" > "$b.new" && crontab "$b.new" && echo "old crontab: $b"`,
		"darwin": `for f in ~/Library/LaunchAgents/my.jobs.*.plist; do launchctl bootout gui/$(id -u) "$f"; rm "$f"; done`,
	} {
		got := recurPrefixCleanup("my.jobs", goos)
		if !strings.HasSuffix(got, ": "+want) {
			t.Errorf("%s: cleanup %q doesn't end with %q", goos, got, want)
		}
		if !strings.Contains(got, "before running recall config doctor") {
			t.Errorf("%s: cleanup %q doesn't come before the sync", goos, got)
		}
	}
}

// A prefix the old binary refused, or one that overlaps the fixed prefix,
// gets no command to paste.
func TestRemovedRecurPrefixNoCommand(t *testing.T) {
	for prefix, why := range map[string]string{
		RecurPrefix:              "",
		"":                       "",
		"x' ; echo INJECTED ; '": "never installed",
		"my jobs":                "never installed",
		"recall":                 "overlaps",
		"recall.recur.extra":     "overlaps",
	} {
		for _, goos := range []string{"linux", "darwin"} {
			got := recurPrefixCleanup(prefix, goos)
			for _, bad := range []string{"crontab", "launchctl", "rm ", "INJECTED"} {
				if strings.Contains(got, bad) {
					t.Errorf("%q on %s: cleanup %q prints %q", prefix, goos, got, bad)
				}
			}
			if why != "" && !strings.Contains(got, why) {
				t.Errorf("%q on %s: cleanup %q doesn't say why (%s)", prefix, goos, got, why)
			}
		}
	}
}

func TestStatePathsUnderHome(t *testing.T) {
	if got := LedgerPath("/home/you"); got != "/home/you/.local/state/recall/ledger.json" {
		t.Errorf("ledger = %q", got)
	}
	if got := CandidatesPath("/home/you"); got != "/home/you/.local/state/recall/learn/candidates.json" {
		t.Errorf("candidates = %q", got)
	}
	if got := PendingDir("/home/you"); got != "/home/you/.local/state/recall/pending" {
		t.Errorf("pending = %q", got)
	}
	if got := UploadedDir("/home/you"); got != "/home/you/.local/state/recall/uploaded" {
		t.Errorf("uploaded = %q", got)
	}
}

func TestSchemaPatternCount(t *testing.T) {
	if len(schema) != 48 {
		t.Errorf("schema has %d patterns, want 48", len(schema))
	}
}

// An s3 store names its bucket; the load error says how to set one.
func TestS3StoreNeedsBucket(t *testing.T) {
	b := base(t)
	write(t, b, "[store]\nkind = \"s3\"\n")
	c, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Settings("/home/you", "laptop-a")
	if err == nil {
		t.Fatal("an s3 store with no bucket loaded")
	}
	for _, want := range []string{"config.toml:2", "store.s3.bucket", "recall config set store.s3.bucket <name>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't mention %s", err, want)
		}
	}
	write(t, b, "[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"bkt\"\n")
	if c, err = Load(b); err != nil {
		t.Fatal(err)
	}
	if s, err := c.Settings("/home/you", "laptop-a"); err != nil || s.Store.S3.Bucket != "bkt" {
		t.Errorf("settings = %+v, %v", s, err)
	}
}

// The printed cron cleanup drops only the old prefix's blocks, a bare
// BEGIN line among them, keeps a BEGIN with no END and what follows, and
// leaves the old crontab in a fresh temp file.
func TestRemovedRecurPrefixCronCleanupRuns(t *testing.T) {
	dir := t.TempDir()
	tab := filepath.Join(dir, "tab")
	script := "#!/bin/sh\nif [ \"$1\" = \"-l\" ]; then cat \"" + tab + "\"; else cp \"$1\" \"" + tab + "\"; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "crontab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	_, cmd, _ := strings.Cut(recurPrefixCleanup("my.jobs", "linux"), "recall config doctor: ")
	for name, tc := range map[string]struct{ in, want string }{
		"blocks": {"0 8 * * * mine\n# BEGIN recall-recur my.jobs (generated)\n0 9 * * * old\n# END recall-recur my.jobs\n" +
			"# BEGIN recall-recur my.jobs\n0 10 * * * bare\n# END recall-recur my.jobs\n" +
			"# BEGIN recall-recur my.jobsx (generated)\n0 11 * * * other\n# END recall-recur my.jobsx\n" +
			"# BEGIN recall-recur recall.recur (generated)\n0 12 * * 1 sync\n# END recall-recur recall.recur\n",
			"0 8 * * * mine\n# BEGIN recall-recur my.jobsx (generated)\n0 11 * * * other\n# END recall-recur my.jobsx\n" +
				"# BEGIN recall-recur recall.recur (generated)\n0 12 * * 1 sync\n# END recall-recur recall.recur\n"},
		"no END": {"0 8 * * * mine\n# BEGIN recall-recur my.jobs (generated)\n0 9 * * * kept\n0 10 * * * kept too\n",
			"0 8 * * * mine\n# BEGIN recall-recur my.jobs (generated)\n0 9 * * * kept\n0 10 * * * kept too\n"},
	} {
		if err := os.WriteFile(tab, []byte(tc.in), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("/bin/sh", "-c", cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		if got, _ := os.ReadFile(tab); string(got) != tc.want {
			t.Errorf("%s: crontab = %q, want %q", name, got, tc.want)
		}
		backup, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "old crontab: ")
		if old, err := os.ReadFile(backup); !ok || err != nil || string(old) != tc.in {
			t.Errorf("%s: backup %q = %q, %v", name, backup, old, err)
		}
	}
}
