package main

import (
	"strings"
	"testing"
)

// A learn.review that names no publisher stops the propose before the
// model is called.
func TestProposeStopsOnAnUnknownReviewBeforeTheModel(t *testing.T) {
	for _, tc := range []struct {
		review  string
		reduces int
	}{{"branch", 1}, {"prs", 0}} {
		newSyncStore(t)
		claim(t, "laptop-a")
		f := newSyncFixture(t, "memtest", "laptop-a", "")
		f.clk.T = monday
		f.transcript(t, "sess", monday.AddDate(0, 0, -2))
		f.env.settings.Learn.Review = tc.review
		_, out, errOut := f.sync(t, false)
		if got := reduces(f.runner.calls); got != tc.reduces {
			t.Errorf("learn.review = %q: %d reduce call(s), want %d\n%s\n%s", tc.review, got, tc.reduces, out, errOut)
		}
		if named := strings.Contains(out+errOut, `review "prs"`); named != (tc.review == "prs") {
			t.Errorf("learn.review = %q: the output names the value: %v\n%s\n%s", tc.review, named, out, errOut)
		}
	}
}
