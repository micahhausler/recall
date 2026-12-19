package learn

import (
	"strings"
	"testing"
)

// The file without a rule holds none of the rule's indented detail.
func TestWithoutBulletDropsRuleDetail(t *testing.T) {
	content := "# Rules\n\n- " + outgrownRule + "\n  - For example, write \"=foo\" in zsh.\n\n  It also covers ==.\n\n- Use tabs in config files.\n  - Never spaces.\n"
	got := withoutBullet(content, outgrownRule)
	if strings.Contains(got, "=foo") || strings.Contains(got, "It also covers") {
		t.Errorf("the rule's own detail survives its removal:\n%s", got)
	}
	if want := "# Rules\n\n\n- Use tabs in config files.\n  - Never spaces.\n"; got != want {
		t.Errorf("without the rule = %q, want %q", got, want)
	}
}
