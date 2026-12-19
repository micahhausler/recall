package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/spf13/cobra"
)

const eventsUsage = `Usage:
  recall events [--since T] [--harness NAME] [PATH...]

Prints normalized transcript events as JSONL. With no PATH, every session of
every enabled harness on this machine. A PATH is a transcript, a directory
of them, or a week's .tar.zst archive. The harness whose source directory
holds the PATH reads it, or the one --harness names. --since takes RFC 3339,
a date, or a window like 90d or 24h. A session that can't be read is named
on stderr and skipped, and the exit code is then 1.
`

func newEventsCmd() *cobra.Command {
	var since, harnessName string
	c := &cobra.Command{
		Use:  "events [PATH...]",
		Long: eventsUsage,
		Args: cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error { return exit(cmdEvents(since, harnessName, args)) },
	}
	c.Flags().StringVar(&since, "since", "", "only events at or after this time")
	c.Flags().StringVar(&harnessName, "harness", "", "read only this harness")
	return c
}

func cmdEvents(since, harnessName string, paths []string) int {
	env, err := loadArchiveEnv()
	if err != nil {
		return fail(err)
	}
	cutoff, err := parseSince(since, env.clk.Now())
	if err != nil {
		return fail(err)
	}
	hs := env.harnesses
	if harnessName != "" {
		hs = nil
		for _, h := range env.harnesses {
			if h.Name() == harnessName {
				hs = append(hs, h)
			}
		}
		if len(hs) == 0 {
			return fail(fmt.Errorf("no enabled harness %q", harnessName))
		}
	}

	var all []events.Event
	skipped := 0
	skip := func(path string, err error) {
		skipped++
		fmt.Fprintf(os.Stderr, "recall: warning: skipped %s: %s\n", path, scrubOut(err.Error()))
	}
	if len(paths) == 0 {
		for _, h := range hs {
			sessions, err := h.Sessions()
			if err != nil {
				return fail(err)
			}
			for _, s := range sessions {
				evs, err := h.ReadSessionFile(s.Path, env.settings.Host)
				if err != nil {
					skip(s.Path, err)
					continue
				}
				all = append(all, evs...)
			}
		}
	}
	for _, path := range paths {
		evs, err := readPath(hs, path, env.settings.Host, skip)
		if err != nil {
			skip(path, err)
			continue
		}
		all = append(all, evs...)
	}
	if !cutoff.IsZero() {
		kept := all[:0]
		for _, e := range all {
			if t, err := time.Parse(time.RFC3339, e.Timestamp); err == nil && !t.Before(cutoff) {
				kept = append(kept, e)
			}
		}
		all = kept
	}
	if err := events.WriteJSONL(os.Stdout, all); err != nil {
		return fail(err)
	}
	if skipped > 0 {
		fmt.Fprintf(os.Stderr, "recall: skipped %d session(s) that couldn't be read\n", skipped)
		return 1
	}
	return 0
}

// harnessFor picks the harness that reads path: the one whose source
// directory holds it, else the one a week's archive key names
// (<harness>/<host>/<year>/W<week>.tar.zst), else the one the path segment
// nearest the file names, else the first.
func harnessFor(hs []harness.Harness, path string) harness.Harness {
	abs, _ := filepath.Abs(path)
	for _, h := range hs {
		if rel, err := filepath.Rel(h.SourceDir(), abs); err == nil && !strings.HasPrefix(rel, "..") {
			return h
		}
	}
	named := func(name string) harness.Harness {
		for _, h := range hs {
			if h.Name() == name {
				return h
			}
		}
		return nil
	}
	segs := strings.Split(filepath.ToSlash(abs), "/")
	// A host can be named like a harness.
	if n := len(segs); n >= 4 {
		if name, _, _, ok := archive.ParseKey(strings.Join(segs[n-4:], "/")); ok {
			if h := named(name); h != nil {
				return h
			}
		}
	}
	for i := len(segs) - 1; i >= 0; i-- {
		if h := named(segs[i]); h != nil {
			return h
		}
	}
	return hs[0]
}

// readPath reads path; a session in a directory that can't be read goes to
// skip, and the walk goes on.
func readPath(hs []harness.Harness, path, host string, skip func(string, error)) ([]events.Event, error) {
	h := harnessFor(hs, path)
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	switch {
	case st.IsDir():
		// WalkDir doesn't follow a link, the root included.
		root := path
		if dir, err := filepath.EvalSymlinks(path); err == nil {
			root = dir
		}
		var all []events.Event
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if rel, rerr := filepath.Rel(root, p); rerr == nil {
				p = filepath.Join(path, rel) // as the caller named it
			}
			if _, ok := h.SessionID(p); !ok {
				return nil
			}
			evs, err := h.ReadSessionFile(p, host)
			if err != nil {
				skip(p, err)
				return nil
			}
			all = append(all, evs...)
			return nil
		})
		return all, err
	case strings.HasSuffix(path, ".tar.zst"):
		// An archived week names its host in the key path; the local host
		// doesn't apply to a downloaded archive.
		return harness.ReadTarZst(h, path, "")
	default:
		return h.ReadSessionFile(path, host)
	}
}

var windowRE = regexp.MustCompile(`^(\d+)([dhm])$`)

// parseSince reads RFC 3339, a date, a window like 90d, 24h, or 30m, or
// "all" for no cutoff.
func parseSince(s string, now time.Time) (time.Time, error) {
	if s == "" || s == "all" {
		return time.Time{}, nil
	}
	if m := windowRE.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute}[m[2]]
		return now.Add(-time.Duration(n) * unit), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad --since %q; want RFC 3339, a date, or a window like 90d", s)
}
