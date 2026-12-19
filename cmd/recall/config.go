package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/micahhausler/recall/internal/config"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const configUsage = `Usage:
  recall config show               the merged config, with where each value came from
  recall config show --defaults    every key with the value recall uses on this machine, marking the keys a file sets
  recall config get <dotted.key>   print one value (exit 1 if unset)
  recall config set <dotted.key> <value>   write one key to config.d/90-set.local.toml
  recall config doctor [--yes] [--dry-run]   check the setup, say what broke, and fix it
`

func newConfigCmd() *cobra.Command {
	c := &cobra.Command{
		Use:  "config",
		Long: configUsage,
		Args: cobra.ArbitraryArgs,
		RunE: usageOnly,
	}
	var defaults bool
	show := &cobra.Command{
		Use:  "show",
		Args: exactly(0),
		RunE: func(*cobra.Command, []string) error {
			return withConfigBase(func(base, home string) int { return configShow(base, home, defaults) })
		},
	}
	show.Flags().BoolVar(&defaults, "defaults", false, "every key with the value recall uses on this machine")
	get := &cobra.Command{
		Use:               "get KEY",
		Args:              exactly(1),
		ValidArgsFunction: completeConfigArgs(false),
		RunE: func(_ *cobra.Command, args []string) error {
			return withConfigBase(func(base, _ string) int { return configGet(base, args[0]) })
		},
	}
	// set parses no flags, so a value may start with a dash.
	set := &cobra.Command{
		Use:                "set KEY VALUE",
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		ValidArgsFunction:  completeConfigArgs(true),
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
				return c.Help()
			}
			if len(args) != 2 {
				return usageError{c, ""}
			}
			return withConfigBase(func(base, home string) int { return configSet(base, home, args[0], args[1]) })
		},
	}
	c.AddCommand(show, get, set, newDoctorCmd())
	return c
}

// withConfigBase runs f with the config base and the home directory.
func withConfigBase(f func(base, home string) int) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return exit(fail(err))
	}
	home = filepath.Clean(home)
	return exit(f(config.DefaultBase(home), home))
}

// configShow prints each key a file sets with its origin, or with
// defaults every key with the value recall uses.
func configShow(base, home string, defaults bool) int {
	c, err := loadConfig(base)
	if err != nil {
		return fail(err)
	}
	if defaults {
		hostname, _ := osHostname()
		if err := showDefaults(os.Stdout, c, home, shortHost(hostname), term.IsTerminal(int(os.Stdout.Fd())), stdoutWidth()); err != nil {
			return fail(err)
		}
		return 0
	}
	var rows []configRow
	for _, key := range c.Leaves() {
		v, _ := c.Get(key)
		o, _ := c.Origin(key)
		rows = append(rows, configRow{fmt.Sprintf("%s = %s", key, formatValue(v)), tilde(o.String(), home)})
	}
	writeConfigRows(os.Stdout, rows, stdoutWidth(), "", false)
	return 0
}

// configRow is a key = value and, when a file sets it, its origin.
type configRow struct{ text, origin string }

// writeConfigRows aligns rows' origins; at a width, a row too long to fit
// puts its origin on the next line.
func writeConfigRows(w io.Writer, rows []configRow, width int, mark string, bold bool) {
	room := width - len(mark) - 2
	col, most := 0, 0
	for _, c := range rows {
		if c.origin == "" {
			continue
		}
		if width <= 0 {
			col = max(col, len(c.text))
			continue
		}
		// the column that keeps the most rows on one line
		n := 0
		for _, r := range rows {
			if r.origin != "" && len(r.text) <= len(c.text) && len(c.text)+len(r.origin) <= room {
				n++
			}
		}
		if n > most || n == most && n > 0 && len(c.text) < col {
			col, most = len(c.text), n
		}
	}
	fits := func(r configRow) bool {
		return width <= 0 || len(r.text) <= col && col+len(r.origin) <= room
	}
	line := func(s string) {
		if bold {
			s = "\x1b[1m" + s + "\x1b[0m"
		}
		fmt.Fprintln(w, s)
	}
	for _, r := range rows {
		switch {
		case r.origin == "" && mark != "":
			fmt.Fprintln(w, "  "+r.text)
		case r.origin == "":
			fmt.Fprintln(w, r.text)
		case fits(r):
			line(fmt.Sprintf("%s%-*s  %s", mark, col, r.text, r.origin))
		default:
			line(mark + r.text)
			line("    " + r.origin)
		}
	}
}

// configGet prints one key's value: an array one element a line, and a
// table its keys; exit 1 when unset.
func configGet(base, key string) int {
	c, err := loadConfig(base)
	if err != nil {
		return fail(err)
	}
	v, ok := c.Get(key)
	if !ok {
		return 1
	}
	switch tv := v.(type) {
	case []any:
		for _, e := range tv {
			fmt.Println(plainValue(e))
		}
	case map[string]any:
		keys := make([]string, 0, len(tv))
		for k := range tv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Println(strings.Join(keys, "\n"))
	default:
		fmt.Println(plainValue(v))
	}
	return 0
}

// configSet writes one key, refusing a wrong-typed value, then fails on a
// config that won't load and warns about any other problem, such as a
// later file that still sets the key.
func configSet(base, home, key, value string) int {
	target, err := config.Set(base, key, value)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("wrote %s to %s\n", key, tilde(target, home))
	c, err := loadConfig(base)
	if err != nil {
		return fail(err)
	}
	// a file loaded after the drop-in still wins
	if o, ok := c.Origin(key); ok && o.File != target {
		fmt.Fprintf(os.Stderr, "recall: warning: %s also sets %s and loads after %s, so its value wins\n", tilde(o.String(), home), key, config.SetFile)
	}
	h, _ := osHostname()
	if _, err := c.Settings(home, shortHost(h)); err != nil {
		fmt.Fprintf(os.Stderr, "recall: warning: %s\n", scrubOut(err.Error()))
	}
	return 0
}

// osHostname is os.Hostname; tests replace it.
var osHostname = os.Hostname

// showDefaults prints every schema key with the value recall uses, and each
// key a file sets with its value and origin, bold when bold is set and
// marked * otherwise, laid out for width.
func showDefaults(w io.Writer, c *config.Config, home, hostname string, bold bool, width int) error {
	defs, err := config.Defaults(c, home, hostname)
	if err != nil {
		return err
	}
	var rows []configRow
	setRow := func(key string) configRow {
		v, _ := c.Get(key)
		o, _ := c.Origin(key)
		return configRow{fmt.Sprintf("%s = %s", key, formatValue(v)), tilde(o.String(), home)}
	}
	leaves := c.Leaves()
	printed := map[string]bool{}
	for i, d := range defs {
		if _, ok := c.Origin(d.Key); ok {
			rows = append(rows, setRow(d.Key))
		} else {
			rows = append(rows, configRow{text: fmt.Sprintf("%s = %s", d.Key, d.Value)})
		}
		printed[d.Key] = true
		if d.Key == d.Pattern || (i+1 < len(defs) && defs[i+1].Pattern == d.Pattern) {
			continue
		}
		// The rest of the pattern's instances a file sets.
		for _, key := range leaves {
			if d.Matches(key) && !printed[key] {
				rows = append(rows, setRow(key))
				printed[key] = true
			}
		}
	}
	mark := "* "
	if bold {
		mark = ""
	}
	writeConfigRows(w, rows, width, mark, bold)
	return nil
}

// warnedKeys holds the ignored keys already warned about in this process.
var (
	warnedMu   sync.Mutex
	warnedKeys = map[string]bool{}
)

// loadConfig loads the config and warns on stderr, once per key per
// process, about each key it ignored.
func loadConfig(base string) (*config.Config, error) {
	c, err := config.Load(base)
	if err != nil {
		return nil, err
	}
	warnedMu.Lock()
	defer warnedMu.Unlock()
	for _, w := range c.Warnings() {
		if warnedKeys[w.Key] {
			continue
		}
		warnedKeys[w.Key] = true
		fmt.Fprintf(os.Stderr, "recall: %s\n", w)
	}
	return c, nil
}

func formatValue(v any) string {
	switch tv := v.(type) {
	case string:
		return fmt.Sprintf("%q", tv)
	case []any:
		parts := make([]string, len(tv))
		for i, e := range tv {
			parts[i] = formatValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func plainValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func tilde(path, home string) string { return config.Tilde(path, home) }
