package review

import (
	"strings"
	"testing"
)

func TestRemoteSlugNeverCarriesCredentials(t *testing.T) {
	for _, remote := range []string{
		"https://you:p%ss@example.com/you/example.git",
		"https://you:pa ss@example.com/you/example.git",
		"https://you:secret@example.com:port/you/example.git",
		"ssh://git@example.com:v3/you/example",
	} {
		got := RemoteSlug(remote)
		if strings.Contains(got, "p%ss") || strings.Contains(got, "pa ss") || strings.Contains(got, "secret") || strings.Contains(got, "@") {
			t.Errorf("RemoteSlug(%q) = %q, which carries the URL's user or password", remote, got)
		}
	}
}

// A URL net/url refuses gets the slug its parsed form would.
func TestRemoteSlugUnparsedURL(t *testing.T) {
	for remote, want := range map[string]string{
		"https://you:p%ss@example.com/you/example.git":         "example.com/you/example",
		"https://you:p%ss@Example.com:8443/you/example.git/":   "example.com/you/example",
		"https://you:p%ss@example.com/you/example.git?x=token": "example.com/you/example",
		"https://you:p%ss@example.com/you/example.git#token":   "example.com/you/example",
		"https://you:p%ss@[2001:db8::1]:8443/you/example.git":  "2001:db8::1/you/example",
		"https://you:p%ss@example.com":                         "",
	} {
		if got := RemoteSlug(remote); got != want {
			t.Errorf("RemoteSlug(%q) = %q, want %q", remote, got, want)
		}
	}
}
