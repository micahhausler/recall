package main

import (
	"strings"
	"testing"
)

// --lookback takes 1 or more; 0 and below are usage errors before anything runs.
func TestLookbackZeroIsUsageError(t *testing.T) {
	for _, args := range [][]string{
		{"archive", "--lookback", "0"},
		{"archive", "--lookback", "-1"},
		{"archive-chats", "run", "--lookback", "0"},
		{"archive-chats", "--lookback", "0"},
	} {
		_, ac := recordExec(t)
		code, _, errText := capture(t, args...)
		if code != 2 || len(*ac) != 0 || !strings.Contains(errText, "--lookback must be at least 1") {
			t.Errorf("recall %v = %d, %q, ran %v; want 2 and nothing run", args, code, errText, *ac)
		}
	}
	_, ac := recordExec(t)
	if code, _, errText := capture(t, "archive", "--lookback", "1"); code != 0 || len(*ac) != 1 || (*ac)[0].o.lookback != 1 {
		t.Errorf("--lookback 1 = %d, %q, %v", code, errText, *ac)
	}
}
