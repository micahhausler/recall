package model

import (
	"context"
	"errors"
	"testing"
)

func TestPing(t *testing.T) {
	call := Call{Model: "m", Effort: "low"}
	for _, tc := range []struct {
		name string
		f    *Fake
		ok   bool
	}{
		{"answers", &Fake{Response: "ok"}, true},
		{"blank", &Fake{Response: " \n"}, false},
		{"error", &Fake{Err: errors.New("not signed in")}, false},
	} {
		err := Ping(context.Background(), tc.f, call)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if len(tc.f.Calls) != 1 || tc.f.Calls[0] != (FakeCall{Model: "m", Effort: "low", Input: PingPrompt}) {
			t.Errorf("%s: calls = %+v", tc.name, tc.f.Calls)
		}
	}
	if err := Ping(context.Background(), &Fake{Err: errors.New("not signed in")}, call); err == nil || err.Error() != "not signed in" {
		t.Errorf("err = %v, want the runner's own", err)
	}
}
