package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/config"
)

// learnStateRoot is where reduce runs land, one dated directory each.
func learnStateRoot(env *archiveEnv) string {
	return filepath.Join(config.StateDir(env.home), "learn")
}

// runDirRE is a reduce run directory's name: the date, with a suffix for a
// day's second and later runs.
var runDirRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(-\d+)?$`)

// freshRunDir is where today's reduce lands: the day's dated directory,
// unless a run already sits there (it holds a proposals.md), in which case
// the day's first free suffixed sibling (-2, -3, ...), the way review ids
// suffix. A second reduce the same day then never overwrites an existing
// run's proposals, applied or still waiting; a following apply picks the
// day's newest unapplied run, so the new proposals are what it stages.
func freshRunDir(root string, now time.Time) string {
	date := now.Format("2006-01-02")
	dir := filepath.Join(root, date)
	for n := 2; ; n++ {
		if _, err := os.Stat(filepath.Join(dir, "proposals.md")); err != nil {
			return dir
		}
		dir = filepath.Join(root, fmt.Sprintf("%s-%d", date, n))
	}
}

// runDirOrder is a run directory's place within its day: 1 for the dated
// directory, its suffix for a rerun.
func runDirOrder(dir string) int {
	base := filepath.Base(dir)
	if len(base) <= len("2006-01-02") {
		return 1
	}
	n, _ := strconv.Atoi(base[len("2006-01-02-"):])
	return n
}

// latestRun returns the newest reduce run under root that holds a
// proposals.md: the newest day's run, and within that day the newest rerun
// no apply has finished, since a suffixed sibling holds proposals the
// day's earlier runs don't. An unapplied run from an older day is never
// the answer: the owner saw it and chose not to apply it, and --from
// reaches it explicitly. When every run of the newest day is applied, the
// newest answers, so an apply by hand still says "already applied"
// instead of failing.
func latestRun(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	var runs []string
	for _, e := range entries {
		if !e.IsDir() || !runDirRE.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "proposals.md")); err == nil {
			runs = append(runs, dir)
		}
	}
	if len(runs) == 0 {
		return "", fmt.Errorf("no reduce run with a proposals.md under %s; run `recall learn reduce` first", root)
	}
	sort.Slice(runs, func(i, j int) bool {
		di, dj := filepath.Base(runs[i])[:len("2006-01-02")], filepath.Base(runs[j])[:len("2006-01-02")]
		if di != dj {
			return di < dj
		}
		return runDirOrder(runs[i]) < runDirOrder(runs[j])
	})
	day := filepath.Base(runs[len(runs)-1])[:len("2006-01-02")]
	for i := len(runs) - 1; i >= 0 && strings.HasPrefix(filepath.Base(runs[i]), day); i-- {
		if _, err := os.Stat(filepath.Join(runs[i], "apply.json")); err != nil {
			return runs[i], nil
		}
	}
	return runs[len(runs)-1], nil
}
