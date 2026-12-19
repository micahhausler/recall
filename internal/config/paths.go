package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ExpandHome expands a leading ~ or $HOME in a path, and any other
// variable from the environment; config paths are guarded to the first.
func ExpandHome(p, home string) string {
	switch {
	case p == "~" || p == "$HOME":
		return home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "$HOME/"):
		return filepath.Join(home, p[len("$HOME/"):])
	case strings.HasPrefix(p, "${HOME}/"):
		return filepath.Join(home, p[len("${HOME}/"):])
	}
	return os.Expand(p, func(name string) string {
		if name == "HOME" {
			return home
		}
		return os.Getenv(name)
	})
}

// guarded refuses a path key's value unless it is absolute or starts
// with ~/ or $HOME/ and holds no other variable, and refuses $HOME or ~
// when this machine has no home directory.
func (d *decoder) guarded(key, raw string) bool {
	if d.err != nil {
		return false
	}
	rest, underHome := homeRest(raw)
	switch name := firstVar(rest); {
	case underHome && d.home == "":
		d.fail(key, "%s %q reads $HOME, which has no value here", key, raw)
	case name != "" && underHome:
		d.fail(key, "%s %q holds $%s, and a path that starts with ~/ or $HOME/ expands no other variable; write its value out", key, raw, name)
	case name != "":
		d.fail(key, "%s %q reads $%s; a path expands only a leading ~/ or $HOME/, so write the rest out", key, raw, name)
	case !underHome && !filepath.IsAbs(raw):
		d.fail(key, "%s %q isn't an absolute path or one under ~", key, raw)
	}
	return d.err == nil
}

// homeRest is what follows a leading ~ or $HOME in p, and whether p
// starts with one.
func homeRest(p string) (string, bool) {
	for _, h := range []string{"~", "$HOME", "${HOME}"} {
		if p == h {
			return "", true
		}
		if rest, ok := strings.CutPrefix(p, h+"/"); ok {
			return rest, true
		}
	}
	return p, false
}

// firstVar names the first variable os.Expand would read from p, or "".
func firstVar(p string) string {
	name := ""
	os.Expand(p, func(n string) string {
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
