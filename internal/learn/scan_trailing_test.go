package learn

import "testing"

// What trails a bullet's line doesn't decide whether it is a rule.
func TestScanBulletsTrailingWhitespace(t *testing.T) {
	for name, c := range map[string]struct {
		file string
		want []string
	}{
		"trailing space":   {"- one \n- two\n", []string{"one", "two"}},
		"no-break space":   {"- one\u00a0\n- two\n", []string{"one", "two"}},
		"hard break":       {"- one  \n  - detail  \n- two\n", []string{"one", "two"}},
		"CRLF":             {"- one\r\n  - detail\r\n- two\r\n", []string{"one", "two"}},
		"CRLF frontmatter": {"---\r\nfileMatchPattern:\r\n- '*.go'\r\n---\r\n- one\r\n", []string{"one"}},
	} {
		var got []string
		for _, b := range scanBullets([]byte(c.file)) {
			got = append(got, b.text)
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: rules = %q, want %q", name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: rules = %q, want %q", name, got, c.want)
			}
		}
	}
}
