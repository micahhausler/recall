package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/store"
)

func TestGUIPaths(t *testing.T) {
	linux := strings.Join(guiPaths("linux"), ":")
	if linux != "/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Errorf("linux = %s", linux)
	}
	darwin := strings.Join(guiPaths("darwin"), ":")
	for _, want := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/opt/homebrew/bin", "/usr/local/bin"} {
		if !strings.Contains(darwin+":", want+":") {
			t.Errorf("darwin %s misses %s", darwin, want)
		}
	}
}

func TestOffGUIPath(t *testing.T) {
	dir := t.TempDir()
	onPath := filepath.Join(dir, "on")
	elsewhere := filepath.Join(dir, "elsewhere")
	for _, d := range []string{onPath, elsewhere} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{onPath}

	// A binary in a GUI path warns about nothing.
	if msg := offGUIPath(filepath.Join(onPath, "recall"), paths); msg != "" {
		t.Errorf("a binary on the GUI PATH warned: %s", msg)
	}

	// One anywhere else warns, naming its directory and the PATH.
	msg := offGUIPath(filepath.Join(elsewhere, "recall"), paths)
	for _, want := range []string{"warning", elsewhere, onPath} {
		if !strings.Contains(msg, want) {
			t.Errorf("warning %q misses %q", msg, want)
		}
	}

	// A binary reachable through a link on a GUI path is fine: that's how
	// Homebrew installs land.
	real := filepath.Join(elsewhere, "recall")
	if err := os.WriteFile(real, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(onPath, "recall")); err != nil {
		t.Fatal(err)
	}
	if msg := offGUIPath(real, paths); msg != "" {
		t.Errorf("a linked binary warned: %s", msg)
	}
}

// With two machines on one store, only one runs the reduce: the first init
// claims learn/reducer, and the second reads the claim and observes only.
func TestOneReducerPerStore(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()

	// Machine a: nothing has claimed the store, so init turns the reduce on
	// and claims it.
	host, err := loop.ReadClaim(ctx, st)
	if err != nil || host != "" {
		t.Fatalf("fresh store reducer = %q, %v", host, err)
	}
	if err := loop.TakeClaim(ctx, st, "laptop-a"); err != nil {
		t.Fatal(err)
	}

	// Machine b: the claim holds, and a race for it changes nothing.
	host, err = loop.ReadClaim(ctx, st)
	if err != nil || host != "laptop-a" {
		t.Fatalf("claimed store reducer = %q, %v", host, err)
	}
	if err := loop.TakeClaim(ctx, st, "laptop-b"); err != nil {
		t.Fatalf("a second claim should be a no-op: %v", err)
	}
	if host, _ = loop.ReadClaim(ctx, st); host != "laptop-a" {
		t.Errorf("reducer = %q, want the first claim kept", host)
	}

	// Re-running init on the reducer is also a no-op.
	if err := loop.TakeClaim(ctx, st, "laptop-a"); err != nil {
		t.Fatal(err)
	}
}

// fakeKiroCLI puts a kiro-cli on PATH that runs script with $REC set to a
// directory it can record into, and points init at it.
func fakeKiroCLI(t *testing.T, script string) (rec string) {
	t.Helper()
	bin, rec := t.TempDir(), t.TempDir()
	body := "#!/bin/sh\nREC=" + rec + "\n" + script
	if err := os.WriteFile(filepath.Join(bin, "kiro-cli"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("RECALL_HOOK", "")
	old := kiroPowerCLI
	kiroPowerCLI = "kiro-cli"
	t.Cleanup(func() { kiroPowerCLI = old })
	return rec
}

func kiroSettings(on bool) *config.Settings {
	s := &config.Settings{Harnesses: map[string]config.HarnessSettings{"claude": {Enabled: true}}}
	if on {
		s.Harnesses["kiro"] = config.HarnessSettings{Enabled: true}
	}
	return s
}

// kiroCLIWith is a kiro-cli that records every call in $REC/calls and
// runs uninstall for `powers uninstall`.
func kiroCLIWith(uninstall string) string {
	return `echo "$@" >> "$REC/calls"
case "$2" in
uninstall)
` + uninstall + `
;;
install)
echo "$@" > "$REC/args"
echo "$RECALL_HOOK" > "$REC/guard"
cp -R "$3" "$REC/power"
echo 'Installed power "recall"'
;;
esac
`
}

var recordingKiroCLI = kiroCLIWith(`echo 'Uninstalled power "recall"'`)

func kiroCalls(t *testing.T, rec string) string {
	t.Helper()
	calls, _ := os.ReadFile(filepath.Join(rec, "calls"))
	return strings.TrimSpace(string(calls))
}

// With the kiro harness on, init installs the power from a temp dir
// holding exactly the manifest and the keep skill, as they are in the repo,
// and removes the temp dir afterward.
func TestInitKiroPowerInstalls(t *testing.T) {
	rec := fakeKiroCLI(t, recordingKiroCLI)
	var out bytes.Buffer
	if !initKiroPower(context.Background(), &out, kiroSettings(true)) {
		t.Fatalf("not installed: %s", out.String())
	}
	if want := `kiro power: Installed power "recall" (keep skill)`; strings.TrimSpace(out.String()) != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	args, _ := os.ReadFile(filepath.Join(rec, "args"))
	if !strings.HasPrefix(string(args), "powers install ") {
		t.Errorf("args = %q", args)
	}
	if calls := strings.Split(kiroCalls(t, rec), "\n"); len(calls) != 2 || calls[0] != "powers uninstall recall" || !strings.HasPrefix(calls[1], "powers install ") {
		t.Errorf("calls = %q, want uninstall recall then install", calls)
	}
	if guard, _ := os.ReadFile(filepath.Join(rec, "guard")); strings.TrimSpace(string(guard)) != "1" {
		t.Errorf("RECALL_HOOK = %q, want the hook guard set", guard)
	}

	var got []string
	power := filepath.Join(rec, "power")
	err := filepath.WalkDir(power, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(power, path)
		got = append(got, filepath.ToSlash(rel))
		installed, _ := os.ReadFile(path)
		repo, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			return err
		}
		if !bytes.Equal(installed, repo) {
			t.Errorf("%s differs from the repo's", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "plugin.json skills/keep/SKILL.md"
	if strings.Join(got, " ") != want {
		t.Errorf("installed %v, want %s", got, want)
	}

	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	if err != nil || len(left) != 0 {
		t.Errorf("temp dir left behind: %v, %v", left, err)
	}
}

func TestInitKiroPowerHarnessOff(t *testing.T) {
	rec := fakeKiroCLI(t, recordingKiroCLI)
	var out bytes.Buffer
	if initKiroPower(context.Background(), &out, kiroSettings(false)) || out.Len() != 0 {
		t.Errorf("harness off: installed or printed %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(rec, "args")); !os.IsNotExist(err) {
		t.Errorf("harness off ran kiro-cli: %v", err)
	}
}

func TestInitKiroPowerMissingCLI(t *testing.T) {
	fakeKiroCLI(t, recordingKiroCLI)
	kiroPowerCLI = "recall-test-no-such-kiro-cli"
	var out bytes.Buffer
	if initKiroPower(context.Background(), &out, kiroSettings(true)) {
		t.Error("a missing CLI reported an install")
	}
	if !strings.HasPrefix(out.String(), "warning: recall-test-no-such-kiro-cli isn't on PATH") {
		t.Errorf("output = %q", out.String())
	}
}

func TestInitKiroPowerFailingCLI(t *testing.T) {
	fakeKiroCLI(t, "echo 'not logged in' >&2\nexit 3\n")
	var out bytes.Buffer
	if initKiroPower(context.Background(), &out, kiroSettings(true)) {
		t.Error("a failing CLI reported an install")
	}
	for _, want := range []string{"warning: couldn't install the keep skill into Kiro", "exit status 3", "not logged in"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q misses %q", out.String(), want)
		}
	}
	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	if err != nil || len(left) != 0 {
		t.Errorf("temp dir left behind: %v, %v", left, err)
	}
}

// A machine without the power installs it: uninstall's "not installed"
// failure is fine.
func TestInitKiroPowerNotInstalledYet(t *testing.T) {
	for _, c := range []struct {
		msg  string
		exit int
	}{
		{`"recall" is not installed`, 1},
		{`"recall" is not installed`, 0},
		{`Error: power 'recall' doesn't exist`, 1},
		{`Error: power "recall" is not installed`, 1},
		{`Error: Power recall Not Found`, 1},
		{`Error: power recall does not exist`, 1},
		{`Error: no such power: recall`, 1},
	} {
		t.Run(fmt.Sprintf("%s exit %d", c.msg, c.exit), func(t *testing.T) {
			quoted := "'" + strings.ReplaceAll(c.msg, "'", `'\''`) + "'"
			rec := fakeKiroCLI(t, kiroCLIWith(fmt.Sprintf("echo %s >&2; exit %d", quoted, c.exit)))
			var out bytes.Buffer
			if !initKiroPower(context.Background(), &out, kiroSettings(true)) {
				t.Fatalf("not installed: %s", out.String())
			}
			if want := `kiro power: Installed power "recall" (keep skill)`; strings.TrimSpace(out.String()) != want {
				t.Errorf("output = %q, want %q", out.String(), want)
			}
			if _, err := os.Stat(filepath.Join(rec, "power", "plugin.json")); err != nil {
				t.Errorf("power not installed: %v", err)
			}
		})
	}
}

// Any other uninstall failure fails the install, with its message, and
// install never runs.
func TestInitKiroPowerUninstallFails(t *testing.T) {
	rec := fakeKiroCLI(t, kiroCLIWith(`echo 'permission denied' >&2; exit 2`))
	var out bytes.Buffer
	if initKiroPower(context.Background(), &out, kiroSettings(true)) {
		t.Error("a failing uninstall reported an install")
	}
	for _, want := range []string{"warning: couldn't install the keep skill into Kiro", "powers uninstall", "exit status 2", "permission denied"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q misses %q", out.String(), want)
		}
	}
	if calls := kiroCalls(t, rec); calls != "powers uninstall recall" {
		t.Errorf("calls = %q, want only the uninstall", calls)
	}
}

func TestSkillNames(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
	}{
		{nil, "skills"},
		{[]string{"keep"}, "keep skill"},
		{[]string{"a", "b"}, "a and b skills"},
		{[]string{"a", "b", "c"}, "a, b, and c skills"},
	} {
		if got := skillNames(c.names); got != c.want {
			t.Errorf("skillNames(%q) = %q, want %q", c.names, got, c.want)
		}
	}
}

// Every init fixture runs a fake kiro-cli from its temp dir, never one on
// the machine's PATH, and runInitCode fails a test whose lookup resolves
// outside it.
func TestInitFixtureRunsNoRealKiroCLI(t *testing.T) {
	h := newInitHome(t, vetSessions)
	if err := os.MkdirAll(filepath.Join(h.home, ".kiro", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := exec.LookPath(kiroPowerCLI); err != nil || p != h.kiro {
		t.Fatalf("kiro-cli resolves to %q, %v; want the fixture's %s", p, err, h.kiro)
	}
	h.checkKiroCLI(t)
	out := h.runInit(t, enter+enter+enter+enter+"5"+enter+enter)
	if !strings.Contains(out, `kiro power: Installed power "recall"`) {
		t.Errorf("no install through the fake:\n%s", out)
	}
	if calls, _ := os.ReadFile(filepath.Join(filepath.Dir(h.tab), "calls")); !strings.Contains(string(calls), "powers install ") {
		t.Errorf("the fake kiro-cli recorded %q", calls)
	}
}

// On macOS init pins host to the short hostname before it claims, says
// why, and leaves doctor nothing to say about host.
func TestInitPinsHostOnMacOS(t *testing.T) {
	h := newInitHome(t, vetSessions)
	initGOOS = "darwin"
	out := h.dryRun(t)
	if !strings.Contains(out, "name this machine laptop-a in the store: host pins the short hostname, which macOS changes after a name clash") {
		t.Errorf("summary doesn't propose host:\n%s", out)
	}
	h.runInit(t, enter+enter+enter+"5"+enter+enter)
	c, err := config.Load(config.DefaultBase(h.home))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := c.Get("host"); !ok || v != "laptop-a" {
		t.Fatalf("host = %v, %v", v, ok)
	}
	if claim, _ := os.ReadFile(filepath.Join(h.home, "recall-store", "learn", "reducer")); string(claim) != "laptop-a\n" {
		t.Errorf("claim = %q", claim)
	}
	self, _ := os.Executable()
	d := doctorDeps{home: h.home, base: config.DefaultBase(h.home), hostname: "laptop-a", goos: "darwin",
		scheduler: "cron", self: self, gh: "gh", clk: clock.Real{}, lookPath: exec.LookPath,
		newEnv: func(s *config.Settings) (*archiveEnv, error) {
			return &archiveEnv{home: h.home, settings: s, clk: clock.Real{}}, nil
		},
		openStore: func(ctx context.Context, env *archiveEnv) (store.Store, error) { return initStore(ctx, env, true) },
	}
	var b bytes.Buffer
	runDoctor(context.Background(), &b, d, doctorOpts{dryRun: true})
	if strings.Contains(b.String(), "host") {
		t.Errorf("doctor reports host after init:\n%s", b.String())
	}

	// A host a file sets stays, and Linux never pins it.
	for _, c := range []struct{ goos, toml string }{{"darwin", "host = \"laptop\"\n"}, {"linux", ""}} {
		if _, ok := hostPin(loadText(t, c.toml), c.goos, "laptop-a"); ok {
			t.Errorf("%s with %q pins host", c.goos, c.toml)
		}
	}
}

// In a harness's own home, the git init fix ignores everything but the
// context file.
func TestGitInitFix(t *testing.T) {
	const home = "/home/you"
	for target, want := range map[string]string{
		"/home/you/.claude/CLAUDE.md":          "`git init ~/.claude`, with a .gitignore that ignores everything there but CLAUDE.md",
		"/home/you/.gemini/GEMINI.md":          "`git init ~/.gemini`, with a .gitignore that ignores everything there but GEMINI.md",
		"/home/you/.kiro/steering/AGENTS.md":   "`git init ~/.kiro/steering`",
		"/home/you/src/notes/context/RULES.md": "`git init ~/src/notes/context`",
	} {
		if got := gitInitFix(target, home); got != want {
			t.Errorf("gitInitFix(%q) = %q, want %q", target, got, want)
		}
	}
}

// With codex enabled, the next steps install the plugin into Codex and name
// the /hooks trust step; without it, they don't.
func TestInitNextCodexPlugin(t *testing.T) {
	const step = "codex plugin marketplace add micahhausler/recall && codex plugin add recall@recall"
	for _, enabled := range []bool{false, true} {
		s := &config.Settings{Harnesses: map[string]config.HarnessSettings{}, Recur: config.RecurSettings{Jobs: map[string]config.Job{}}}
		if enabled {
			s.Harnesses[config.HarnessCodex] = config.HarnessSettings{Enabled: true}
		}
		out := captureStdout(t, func() { printInitNext(&archiveEnv{settings: s}, initChoice{}, false, true, nil) })
		if got := strings.Contains(out, step) && strings.Contains(out, "run /hooks to trust its session-start hook"); got != enabled {
			t.Errorf("codex enabled %v:\n%s", enabled, out)
		}
	}
}

// With agy enabled, the next steps install the plugin into Antigravity for its
// skills and do not claim a session-start hook; without it, they omit it.
func TestInitNextAgyPlugin(t *testing.T) {
	const step = "agy plugin install https://github.com/micahhausler/recall"
	for _, enabled := range []bool{false, true} {
		s := &config.Settings{Harnesses: map[string]config.HarnessSettings{}, Recur: config.RecurSettings{Jobs: map[string]config.Job{}}}
		if enabled {
			s.Harnesses[config.HarnessAgy] = config.HarnessSettings{Enabled: true}
		}
		out := captureStdout(t, func() { printInitNext(&archiveEnv{settings: s}, initChoice{}, false, true, nil) })
		if got := strings.Contains(out, step); got != enabled {
			t.Errorf("agy enabled %v:\n%s", enabled, out)
		}
		if strings.Contains(out, "session-start hook") {
			t.Errorf("agy must not claim a session-start hook:\n%s", out)
		}
	}
}
