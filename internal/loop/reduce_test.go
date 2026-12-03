package loop

import (
	"context"
	"testing"
)

// The reducer reads the window it is given and keeps retirement on learn.retire_days.
func TestReducerTakesTheWindow(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	for _, w := range []Window{{}, {Days: 365}, {All: true}} {
		r, _, err := newReducer(ctx, f.env, f.st, nil, w)
		if err != nil {
			t.Fatal(err)
		}
		if r.WindowDays != w.Days || r.AllWindow != w.All || r.RetireDays != 90 {
			t.Errorf("window %+v: reducer window %d, all %v, retire %d", w, r.WindowDays, r.AllWindow, r.RetireDays)
		}
	}
}
