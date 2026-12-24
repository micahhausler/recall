// Package lint finds things context files mention that don't exist on this
// machine: paths, script-like commands, and skill names. It prefers false
// negatives to noisy false positives, so it only checks tokens that clearly
// look like one of those.
package lint

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Finding is one stale mention.
type Finding struct {
	File    string
	Line    int
	Message string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Message)
}

// Linter checks context files.
type Linter struct {
	Home string
	// Names are the skills and slash commands that exist on this machine;
	// a backticked /name is checked against them. Empty means skip the
	// check.
	Names map[string]bool
	// LookPath finds a command; exec.LookPath normally, a fake in tests.
	LookPath func(string) (string, error)
	// Ignore lists absolute paths never reported, such as a side file that
	// sparse checkout deliberately keeps off this machine.
	Ignore map[string]bool
}

var backtickRE = regexp.MustCompile("`([^`\n]+)`")
var atIncludeRE = regexp.MustCompile(`^@\[[^\]\n]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)$`)
var importRE = regexp.MustCompile(`^@(\S+)$`)

// linkRE is a Markdown link, [text](target) with an optional "title".
var linkRE = regexp.MustCompile(`\[[^\]\n]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
var slashRE = regexp.MustCompile(`^/[a-z0-9][a-z0-9-]*$`)
var commandishRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// maxLine is the longest line walk reads.
const maxLine = 16 << 20

// Run lints the files and every file they pull in, depth first: @imports,
// the CLAUDE.md way, and links to local Markdown files, the way AGENTS.md
// and Kiro steering files point at more context.
func (l *Linter) Run(files []string) ([]Finding, error) {
	if l.LookPath == nil {
		l.LookPath = exec.LookPath
	}
	var findings []Finding
	_, err := l.walk(files, func(f Finding) { findings = append(findings, f) })
	if err != nil {
		return nil, err
	}
	return findings, nil
}

// Reach lists the files and every file they pull in, by Run's resolution,
// sorted. A file that can't be read is left out.
func (l *Linter) Reach(files []string) []string {
	seen, _ := l.walk(files, nil)
	out := make([]string, 0, len(seen))
	for path := range seen {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

// walk reads the files and every file they pull in, depth first, and
// returns the ones it read. With report set it lints each line and fails
// on a file it can't open; without, it only follows.
func (l *Linter) walk(files []string, report func(Finding)) (map[string]bool, error) {
	seen := map[string]bool{}
	read := map[string]bool{}
	var walk func(path string) error
	walk = func(path string) error {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if seen[abs] {
			return nil
		}
		seen[abs] = true
		f, err := os.Open(abs)
		if err != nil {
			if report == nil {
				return nil
			}
			return err
		}
		defer f.Close()
		read[abs] = true
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, maxLine)
		n := 0
		var imports []string
		for sc.Scan() {
			n++
			line := sc.Text()
			trimmed := strings.TrimSpace(line)
			if m := atIncludeRE.FindStringSubmatch(trimmed); m != nil {
				target, ok := l.linkTarget(abs, m[1])
				if !ok {
					continue
				}
				if st, err := os.Stat(target); err != nil {
					if report != nil && !l.Ignore[target] {
						report(Finding{abs, n, fmt.Sprintf("include %s: %s doesn't exist", m[1], target)})
					}
				} else if !st.IsDir() {
					imports = append(imports, target)
				}
				continue
			}
			if m := importRE.FindStringSubmatch(trimmed); m != nil {
				target := l.expand(m[1])
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(abs), target)
				}
				if st, err := os.Stat(target); err != nil {
					if report != nil && !l.Ignore[target] {
						report(Finding{abs, n, fmt.Sprintf("import @%s: %s doesn't exist", m[1], target)})
					}
				} else if !st.IsDir() {
					imports = append(imports, target)
				}
				continue
			}
			if report != nil {
				for _, f := range l.lintLine(abs, n, line) {
					report(f)
				}
			}
			for _, m := range linkRE.FindAllStringSubmatch(backtickRE.ReplaceAllString(line, ""), -1) {
				target, ok := l.linkTarget(abs, m[1])
				if !ok {
					continue
				}
				if st, err := os.Stat(target); err != nil {
					if report != nil && !l.Ignore[target] {
						report(Finding{abs, n, fmt.Sprintf("link %s: %s doesn't exist", m[1], target)})
					}
				} else if strings.HasSuffix(target, ".md") && !st.IsDir() {
					imports = append(imports, target)
				}
			}
		}
		// Reach keeps a file it read part of, and what that part pulls in.
		if err := sc.Err(); err != nil && report != nil {
			return fmt.Errorf("%s: %w", abs, err)
		}
		for _, imp := range imports {
			if err := walk(imp); err != nil {
				return err
			}
		}
		return nil
	}
	for _, path := range files {
		if err := walk(path); err != nil {
			return nil, err
		}
	}
	return read, nil
}

// linkTarget resolves a Markdown link to a local file, relative to the
// linking file; ok is false for URLs, anchors, and placeholders.
func (l *Linter) linkTarget(file, link string) (string, bool) {
	link, _, _ = strings.Cut(link, "#")
	if link == "" || strings.Contains(link, ":") || strings.ContainsAny(link, "<>*?$") {
		return "", false
	}
	resolve := func(p string) string {
		p = l.expand(p)
		if !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(file), p)
		}
		return p
	}
	target := resolve(link)
	// A name with a space is linked with URL escapes.
	if u, err := url.PathUnescape(link); err == nil && u != link {
		if _, err := os.Stat(target); err != nil {
			if t := resolve(u); exists(t) {
				target = t
			}
		}
	}
	return target, true
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (l *Linter) lintLine(file string, n int, line string) []Finding {
	var out []Finding
	for _, m := range backtickRE.FindAllStringSubmatch(line, -1) {
		token := m[1]
		if f := l.check(token); f != "" {
			out = append(out, Finding{file, n, f})
		}
	}
	return out
}

// check returns a message when a token clearly names something that doesn't
// exist, and "" otherwise. Tokens with placeholders, globs, or variables
// other than $HOME are skipped.
func (l *Linter) check(token string) string {
	if strings.ContainsAny(token, "*?<>[]()|$") && !strings.Contains(token, "$HOME") {
		return ""
	}
	// `/name`: a skill or slash command, unless it's a path that exists,
	// like `/tmp`.
	if slashRE.MatchString(token) {
		if _, err := os.Stat(token); err == nil {
			return ""
		}
		name := token[1:]
		if len(l.Names) == 0 || l.Names[name] {
			return ""
		}
		return fmt.Sprintf("skill %s: no skill or command named %q on this machine", token, name)
	}
	first, _, hasArgs := strings.Cut(token, " ")
	// `~/path` or `/path`, alone or as a command's first word.
	if strings.HasPrefix(first, "/path/to/") {
		return "" // the docs placeholder, not a path
	}
	if strings.HasPrefix(first, "~/") || strings.HasPrefix(first, "/") || strings.HasPrefix(first, "$HOME/") {
		p := l.expand(first)
		if !strings.HasPrefix(p, "/") {
			return ""
		}
		if _, err := os.Stat(p); err != nil && !l.Ignore[p] {
			return fmt.Sprintf("path %s doesn't exist", first)
		}
		return ""
	}
	// A command's first word, only when it looks script-like (a hyphen, so
	// plain words in prose never match), e.g. `jobs-sync --check`.
	if hasArgs && strings.Contains(first, "-") && !strings.HasPrefix(first, "-") && commandishRE.MatchString(first) && !strings.Contains(first, "/") {
		if _, err := l.LookPath(first); err != nil {
			return fmt.Sprintf("command %s not on PATH", first)
		}
	}
	return ""
}

func (l *Linter) expand(p string) string {
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		return filepath.Join(l.Home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
	case strings.HasPrefix(p, "$HOME/"):
		return filepath.Join(l.Home, p[len("$HOME/"):])
	}
	return p
}
