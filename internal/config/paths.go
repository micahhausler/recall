package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ExpandHome expands a leading ~ or $HOME in a path.
func ExpandHome(p, home string) string {
	switch {
	case p == "~" || p == "$HOME":
		return home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "$HOME/"):
		return filepath.Join(home, p[len("$HOME/"):])
	}
	return os.Expand(p, func(name string) string {
		if name == "HOME" {
			return home
		}
		return os.Getenv(name)
	})
}

// guarded refuses a path the public checks can't compare: one that isn't
// absolute, one built from an environment variable with no value, or one
// that holds a variable ExpandHome leaves as written.
func (d *decoder) guarded(key, raw string) bool {
	switch name, kept := emptyVar(raw), unread(raw); {
	case d.err != nil:
	case name != "":
		d.fail(key, "%s %q reads $%s, which has no value here", key, raw, name)
	case kept != "":
		d.fail(key, "%s %q holds $%s, and a path that starts with ~/ or $HOME/ expands no other variable; write its value out", key, raw, kept)
	case !filepath.IsAbs(ExpandHome(raw, d.home)):
		d.fail(key, "%s %q isn't an absolute path or one under ~", key, raw)
	}
	return d.err == nil
}

// emptyVar names an environment variable ExpandHome reads from p that has
// no value, or "".
func emptyVar(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "$HOME/") {
		return ""
	}
	name := ""
	os.Expand(p, func(n string) string {
		if n != "HOME" && os.Getenv(n) == "" && name == "" {
			name = n
		}
		return ""
	})
	return name
}

// unread names a variable p holds after a leading ~/ or $HOME/, which
// ExpandHome leaves as written, or "".
func unread(p string) string {
	rest, ok := strings.CutPrefix(p, "~/")
	if !ok {
		if rest, ok = strings.CutPrefix(p, "$HOME/"); !ok {
			return ""
		}
	}
	name := ""
	os.Expand(rest, func(n string) string {
		if name == "" {
			name = n
		}
		return ""
	})
	return name
}

// Tilde writes a path under home with a leading ~.
func Tilde(path, home string) string {
	home = filepath.Clean(home)
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + path[len(home):]
	}
	return path
}

// checkRepoNotes refuses a repo notes directory under a keep.public path,
// since repo notes describe other people's repos.
func (c *Config) checkRepoNotes(s *Settings) error {
	o, _ := c.Origin("learn.repo_notes")
	dir := resolved(s.Learn.RepoNotes)
	for _, pub := range s.Keep.Public {
		if inside(dir, resolved(pub)) {
			return fmt.Errorf("%s: learn.repo_notes %s is under keep.public %s; repo notes describe other people's repos and stay private", o, s.Learn.RepoNotes, pub)
		}
	}
	return nil
}

// resolved is path with symlinks resolved as far as it exists, so a
// symlink can't hide that one path is under another.
func resolved(path string) string {
	path = filepath.Clean(path)
	var rest []string
	for {
		if r, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(append([]string{r}, rest...)...)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(append([]string{path}, rest...)...)
		}
		rest = append([]string{filepath.Base(path)}, rest...)
		path = parent
	}
}

// inside reports whether path is dir or below it.
func inside(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}
