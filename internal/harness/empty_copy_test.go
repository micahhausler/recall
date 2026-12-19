package harness

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// A copy of a session that holds no events never replaces one that does,
// whichever is newer and whichever the archive lists first.
func TestReadTarZstKeepsACopyWithEventsOverAnEmptyOne(t *testing.T) {
	older := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	newer := older.Add(24 * time.Hour)
	for _, tc := range []struct {
		name    string
		members []member
	}{
		{"the empty copy last", []member{{"p/a.jsonl", "one two", older}, {"q/copy/a.jsonl", "", newer}}},
		{"the empty copy first", []member{{"q/copy/a.jsonl", "", newer}, {"p/a.jsonl", "one two", older}}},
		{"both as new", []member{{"q/copy/a.jsonl", "", newer}, {"p/a.jsonl", "one two", newer}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evs, err := ReadTarZstFrom(byBase{}, bytes.NewReader(tarZstOf(t, tc.members...)), "laptop-a")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range evs {
				got = append(got, e.Session+":"+e.Text)
			}
			if want := "a:one a:two"; strings.Join(got, " ") != want {
				t.Errorf("events = %q, want %q", strings.Join(got, " "), want)
			}
		})
	}
}
