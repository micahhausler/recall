package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/micahhausler/recall"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/kiropower"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/model/runners"
)

// warn prints the runner CLI and GUI PATH warnings, and reports whether
// the claude harness is on.
func (r *initRun) warn() (claude bool) {
	s := r.env.settings
	if bin := config.DefaultCLI(s.Learn.Runner); bin != "" && r.env.runner == nil {
		if _, err := exec.LookPath(bin); err != nil {
			say("warning: %s isn't on PATH; observe, propose, and apply run through it\n", bin)
		}
	}
	_, claude = s.Harnesses[config.HarnessClaude]
	if exe, err := selfPath(); err == nil && claude {
		if msg := offGUIPath(exe, guiPaths(runtime.GOOS)); msg != "" {
			say("%s\n", msg)
		}
	}
	return claude
}

// printInitNext prints the numbered next steps; timerErr is why the
// scheduler couldn't be read or the timer didn't install.
func printInitNext(env *archiveEnv, ch initChoice, claude, observed bool, timerErr error) {
	s := env.settings
	fmt.Println("\nNext:")
	n := 0
	step := func(format string, args ...any) {
		n++
		say("  %d. "+format+"\n", append([]any{n}, args...)...)
	}
	if claude {
		step("Install the plugin, which carries the keep skill and the session-start hook:")
		fmt.Println("       claude plugin marketplace add micahhausler/recall && claude plugin install recall@recall")
	}
	if _, codex := s.Harnesses[config.HarnessCodex]; codex {
		step("Install the plugin into Codex, then open Codex and run /hooks to trust its session-start hook:")
		fmt.Println("       codex plugin marketplace add micahhausler/recall && codex plugin add recall@recall")
	}
	if _, agy := s.Harnesses[config.HarnessAgy]; agy {
		step("Install the plugin into Antigravity, which carries the skills:")
		fmt.Println("       agy plugin install https://github.com/micahhausler/recall")
	}
	timer, timerOn := s.Recur.Jobs[config.SyncJob]
	switch {
	case timerOn && crontabUnreadable(timerErr):
		step("The timer isn't installed: recall changes your crontab only once `crontab -l` succeeds, and it said %s. "+
			"Fix that; only if `crontab -l` says you have none, `crontab /dev/null` creates an empty one. Then run `recall recur sync`.",
			strconv.Quote(scrubStatus(crontabDetail(timerErr), env.home)))
	case timerOn && timerErr != nil:
		step("The timer isn't installed (%s); fix that, then run `recall recur sync`.", scrubStatus(firstLine(timerErr), env.home))
	case timerOn:
		step("The timer runs `recall sync` %s; `recall status` shows its last run.", config.ScheduleWords(timer.Schedule))
	case s.Recur.RunsLoop(ch.proposes, config.SharedStore(s.Store.Kind)):
		step("Your recur jobs run every step of the loop (`recall status` names them); `recall init --reconfigure` replaces them with the `recall sync` timer.")
	default:
		step("Run `recall sync` each week, or `recall init --reconfigure` to schedule it.")
	}
	if ch.proposes && !s.Recur.JobRuns("propose") {
		step("Nothing proposes on a schedule on this machine; `recall sync` or `recall propose` sends proposals when you run it.")
	}
	if !observed {
		step("See what a first pass over your sessions would cost, then run it:")
		fmt.Printf("       recall observe --since %dd --dry-run\n", mapWindowDays)
		if ch.proposes {
			fmt.Printf("       recall observe --since %dd && recall propose\n", mapWindowDays)
		} else {
			fmt.Printf("       recall observe --since %dd\n", mapWindowDays)
		}
	}
	if ch.s3 != nil && !ch.s3.join {
		if p := s.Store.S3.Profile; p != "" {
			step("On each other machine, run this and choose the run profile " + p + " when init asks:")
		} else {
			step("On each other machine, with the default credential chain's credentials there:")
		}
		fmt.Printf("       recall init --join s3://%s\n", s.Store.S3.Bucket)
	}
	if ch.s3 != nil && ch.s3.join {
		step("`recall config doctor` checks the run profile can write to the bucket.")
	}
	if ch.proposes {
		step("Review what it proposes: learn.review is %q (`recall proposals`).", s.Learn.Review)
		if _, err := runners.OpenEditor(s.Learn.Runner); errors.Is(err, model.ErrNoEditor) {
			say("     learn.runner %q %v, so it applies with no tools and recall writes the files it returns.\n", s.Learn.Runner, model.ErrNoEditor)
		}
	}
}

// kiroPowerCLI is the Kiro CLI initKiroPower installs through.
var kiroPowerCLI = config.DefaultCLI(config.HarnessKiro)

// initKiroPower installs the skills built into the binary into Kiro as a
// power when the kiro harness is on, and reports whether they are
// installed. A missing or failing CLI is a warning: init never fails on it.
func initKiroPower(ctx context.Context, w io.Writer, s *config.Settings) bool {
	if _, on := s.Harnesses[config.HarnessKiro]; !on {
		return false
	}
	power := recall.KiroPower()
	names, err := kiropower.PowerSkills(power)
	if err != nil {
		fmt.Fprintf(w, "warning: couldn't read the Kiro power built into recall: %v\n", err)
		return false
	}
	skills := skillNames(names)
	if _, err := exec.LookPath(kiroPowerCLI); err != nil {
		fmt.Fprintf(w, "warning: %s isn't on PATH, so Kiro doesn't have the %s; rerun `recall init` once it is\n", kiroPowerCLI, skills)
		return false
	}
	line, err := kiropower.InstallPower(ctx, kiroPowerCLI, power)
	if err != nil {
		fmt.Fprintf(w, "warning: couldn't install the %s into Kiro: %v\n", skills, err)
		return false
	}
	fmt.Fprintf(w, "kiro power: %s (%s)\n", line, skills)
	return true
}

// skillNames names a power's skills: "keep skill", "a and b skills",
// "a, b, and c skills".
func skillNames(names []string) string {
	switch len(names) {
	case 0:
		return "skills"
	case 1:
		return names[0] + " skill"
	case 2:
		return names[0] + " and " + names[1] + " skills"
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1] + " skills"
}

// guiPaths is the PATH a GUI-launched harness gets, which reads no shell
// profile: the system defaults, plus Homebrew's directories on macOS.
func guiPaths(goos string) []string {
	paths := []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	if goos == "darwin" {
		paths = append(paths, "/opt/homebrew/bin", "/usr/local/bin")
	}
	return paths
}

// offGUIPath says when the recall binary at exe isn't reachable from the
// PATH a GUI-launched harness gets, so the session hooks there would never
// find it; empty when it is. A link on one of those paths counts, which is
// how a Homebrew install lands.
func offGUIPath(exe string, paths []string) string {
	dir := filepath.Dir(exe)
	for _, p := range paths {
		if dir == p {
			return ""
		}
		if st, err := os.Stat(filepath.Join(p, filepath.Base(exe))); err == nil && st.Mode().IsRegular() {
			return ""
		}
	}
	return fmt.Sprintf("warning: %s isn't on the PATH a GUI-launched harness gets (%s), so its session hooks won't find recall; "+
		"link the binary into one of those directories", dir, strings.Join(paths, ":"))
}
