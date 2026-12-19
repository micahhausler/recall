package recur

import "testing"

func TestParseFieldStepOverflow(t *testing.T) {
	if got, err := parseField("1/99999999999999999999", 0, 59); err == nil {
		t.Errorf("parseField took a step past int: %v", got)
	}
}

// A step that fits an int and not the range holds the first value alone.
func TestParseFieldStepPastRange(t *testing.T) {
	for _, tc := range []struct {
		text   string
		lo, hi int
		want   int
	}{
		{"1/9223372036854775807", 1, 31, 1},
		{"*/9223372036854775807", 1, 31, 1},
		{"5/9223372036854775807", 0, 59, 5},
		{"59/9223372036854775800", 0, 59, 59},
		{"*/100", 1, 31, 1},
	} {
		if got, err := parseField(tc.text, tc.lo, tc.hi); err != nil || len(got) != 1 || got[0] != tc.want {
			t.Errorf("parseField(%q) = %v, %v; want %d alone", tc.text, got, err, tc.want)
		}
	}
	if got, err := parseField("0-59/20", 0, 59); err != nil || len(got) != 3 || got[2] != 40 {
		t.Errorf("parseField(0-59/20) = %v, %v; want 0, 20, and 40", got, err)
	}
}
