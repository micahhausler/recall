package review

import (
	"bytes"
	"context"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var scpRemoteRE = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+)$`)

// Remotes rewrites a remote the way git and ssh on this machine read it:
// InsteadOf maps a prefix to the base git's url.<base>.insteadOf puts in
// its place, and SSHHost names the host an ssh alias connects to.
type Remotes struct {
	InsteadOf map[string]string
	SSHHost   func(alias string) string
}

var (
	remotesMu sync.RWMutex
	remotes   Remotes // empty until UseRemotes; tests set their own
	system    bool    // UseSystemRemotes: read them at first use
	loaded    sync.Once
)

// UseSystemRemotes makes RemoteSlug read this machine's git and ssh
// settings, at its first use; the recall binary calls it, and tests don't.
func UseSystemRemotes() {
	remotesMu.Lock()
	defer remotesMu.Unlock()
	system = true
}

// UseRemotes sets how RemoteSlug rewrites remotes, and returns the setting
// it replaced.
func UseRemotes(r Remotes) Remotes {
	remotesMu.Lock()
	defer remotesMu.Unlock()
	old := remotes
	remotes = r
	return old
}

func currentRemotes() Remotes {
	remotesMu.RLock()
	sys := system
	remotesMu.RUnlock()
	if sys {
		loaded.Do(func() {
			r := SystemRemotes()
			remotesMu.Lock()
			remotes, system = r, false
			remotesMu.Unlock()
		})
	}
	remotesMu.RLock()
	defer remotesMu.RUnlock()
	return remotes
}

// SystemRemotes reads git's global and system insteadOf rewrites, and asks
// ssh -G for each alias's host once, keeping the alias when ssh can't say.
func SystemRemotes() Remotes {
	r := Remotes{}
	cmd := exec.Command("git", "config", "--null", "--get-regexp", `^url\..*\.insteadof$`)
	cmd.Dir = "/"
	out, _ := cmd.Output()
	r.InsteadOf = parseInsteadOf(out)
	var mu sync.Mutex
	hosts := map[string]string{}
	r.SSHHost = func(alias string) string {
		mu.Lock()
		defer mu.Unlock()
		if h, ok := hosts[alias]; ok {
			return h
		}
		hosts[alias] = sshHostname(alias)
		return hosts[alias]
	}
	return r
}

// parseInsteadOf reads git config --null --get-regexp output for
// url.<base>.insteadof keys.
func parseInsteadOf(out []byte) map[string]string {
	m := map[string]string{}
	for _, rec := range strings.Split(string(out), "\x00") {
		key, value, ok := strings.Cut(rec, "\n")
		if !ok || value == "" {
			continue
		}
		base, ok := strings.CutPrefix(key, "url.")
		if base, ok2 := strings.CutSuffix(base, ".insteadof"); ok && ok2 {
			m[value] = base
		}
	}
	return m
}

// sshHostname is the hostname ssh -G gives for alias, or alias.
func sshHostname(alias string) string {
	if strings.HasPrefix(alias, "-") {
		return alias
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh", "-G", alias).Output()
	if err != nil {
		return alias
	}
	return parseSSHG(out, alias)
}

// parseSSHG reads the hostname from ssh -G output, or gives alias.
func parseSSHG(out []byte, alias string) string {
	for _, line := range bytes.Split(out, []byte("\n")) {
		if h, ok := bytes.CutPrefix(line, []byte("hostname ")); ok && len(bytes.TrimSpace(h)) > 0 {
			return string(bytes.TrimSpace(h))
		}
	}
	return alias
}

// rewrite applies the longest insteadOf prefix that matches remote.
func rewrite(remote string, insteadOf ...map[string]string) string {
	best, base := "", ""
	for _, m := range insteadOf {
		for prefix, b := range m {
			if strings.HasPrefix(remote, prefix) && len(prefix) > len(best) {
				best, base = prefix, b
			}
		}
	}
	if best == "" {
		return remote
	}
	return base + remote[len(best):]
}

// RemoteSlug normalizes a git remote URL to host/path, lowercased: no
// scheme, no user or credentials, no port, no .git suffix, after git's
// insteadOf rewrites and with an ssh alias read as its host. The same repo
// cloned over SSH on one machine and HTTPS on another gets one slug.
func RemoteSlug(remote string) string { return RemoteSlugWith(remote, nil) }

// RemoteSlugWith is RemoteSlug with a repo's own insteadOf rewrites too.
func RemoteSlugWith(remote string, insteadOf map[string]string) string {
	r := currentRemotes()
	remote = rewrite(strings.TrimSpace(remote), r.InsteadOf, insteadOf)
	var host, path string
	viaSSH := false
	u, err := url.Parse(remote)
	if err == nil && u.Scheme != "" && u.Host != "" {
		host, path = u.Hostname(), u.Path
		viaSSH = strings.Contains(u.Scheme, "ssh")
	} else if _, rest, isURL := strings.Cut(remote, "://"); err != nil && isURL {
		// A URL git takes and net/url refuses, such as one with a raw % in
		// its password: drop the user and password by hand.
		authority, p, _ := strings.Cut(rest, "/")
		if strings.Contains(p, "@") {
			return ""
		}
		host = authority[strings.LastIndex(authority, "@")+1:]
		if v6, _, ok := strings.Cut(strings.TrimPrefix(host, "["), "]"); ok && strings.HasPrefix(host, "[") {
			host = v6 // an IPv6 literal, as Hostname gives it
		} else {
			host, _, _ = strings.Cut(host, ":")
		}
		// No query or fragment, as u.Path has none.
		if i := strings.IndexAny(p, "?#"); i >= 0 {
			p = p[:i]
		}
		path = p
	} else if m := scpRemoteRE.FindStringSubmatch(remote); m != nil {
		host, path, viaSSH = m[1], m[2], true
	} else {
		return ""
	}
	// An alias is a dotless name; a dotted host is kept as written.
	if viaSSH && r.SSHHost != nil && host != "" && !strings.Contains(host, ".") {
		host = r.SSHHost(host)
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host + "/" + path)
}

// SameRemote reports whether two slugs name one repo, whatever their case
// or a .git suffix.
func SameRemote(a, b string) bool {
	norm := func(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".git") }
	return a != "" && norm(a) == norm(b)
}
