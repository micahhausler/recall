package review

import (
	"net/url"
	"regexp"
	"strings"
)

var scpRemoteRE = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+)$`)

// RemoteSlug normalizes a git remote URL to host/path: no scheme, no user or
// credentials, no port, no .git suffix. The same repo cloned over SSH on one
// machine and HTTPS on another gets one slug.
func RemoteSlug(remote string) string {
	remote = strings.TrimSpace(remote)
	var host, path string
	u, err := url.Parse(remote)
	if err == nil && u.Scheme != "" && u.Host != "" {
		host, path = u.Hostname(), u.Path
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
		host, path = m[1], m[2]
	} else {
		return ""
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host) + "/" + path
}
