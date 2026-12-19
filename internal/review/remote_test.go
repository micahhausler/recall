package review

import "testing"

func TestRemoteSlug(t *testing.T) {
	for in, want := range map[string]string{
		"git@example.com:you/project.git":             "example.com/you/project",
		"https://example.com/you/project.git":         "example.com/you/project",
		"https://you:secret@Example.com/you/project/": "example.com/you/project",
		"ssh://git@example.com:2222/you/project":      "example.com/you/project",
		"example.com:group/sub/project.git":           "example.com/group/sub/project",
		"/srv/git/project.git":                        "",
		"":                                            "",
	} {
		if got := RemoteSlug(in); got != want {
			t.Errorf("RemoteSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

// Slugs are lowercased, follow insteadOf rewrites, and read an ssh alias
// as its host.
func TestRemoteSlugNormalizes(t *testing.T) {
	old := UseRemotes(Remotes{
		InsteadOf: map[string]string{"gh:": "git@example.com:", "https://mirror.example.net/": "https://example.com/"},
		SSHHost: func(alias string) string {
			switch alias {
			case "gh-work":
				return "example.com"
			case "example.com":
				return "ssh.example.com" // a port-443 HostName
			}
			return alias
		},
	})
	defer UseRemotes(old)
	want := "example.com/you/project"
	for _, in := range []string{
		"git@example.com:You/Project.git",
		"gh:you/project",
		"git@gh-work:you/project.git",
		"ssh://git@gh-work:2222/you/project",
		"https://mirror.example.net/you/project",
		"https://EXAMPLE.com:443/You/Project/",
		"repo:you/project",
	} {
		got := RemoteSlugWith(in, map[string]string{"repo:": "https://example.com/"})
		if got != want {
			t.Errorf("RemoteSlug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := RemoteSlug("https://gh-work/you/project"); got != "gh-work/you/project" {
		t.Errorf("an https host was read as an ssh alias: %q", got)
	}
	if !SameRemote("example.com/You/Project", "example.com/you/project.git") || SameRemote("", "") {
		t.Error("SameRemote disagrees")
	}
}

func TestParseRemoteRewrites(t *testing.T) {
	got := parseInsteadOf([]byte("url.git@example.com:.insteadof\ngh:\x00url.https://example.com/.insteadof\nhttps://mirror.example.net/\x00junk\x00"))
	if len(got) != 2 || got["gh:"] != "git@example.com:" || got["https://mirror.example.net/"] != "https://example.com/" {
		t.Errorf("parseInsteadOf = %v", got)
	}
	if h := parseSSHG([]byte("user git\nhostname example.com\nport 22\n"), "gh-work"); h != "example.com" {
		t.Errorf("parseSSHG = %q", h)
	}
	if h := parseSSHG(nil, "gh-work"); h != "gh-work" {
		t.Errorf("parseSSHG with no output = %q, want the alias", h)
	}
}
