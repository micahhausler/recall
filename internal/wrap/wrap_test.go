package wrap

import (
	"errors"
	"strings"
	"testing"
)

func TestLine(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		width    int
		want     string
	}{
		{"fits", "short line", 20, "short line"},
		{"width 0", "a line far longer than any width at all", 0, "a line far longer than any width at all"},
		{"prose", "the quick brown fox jumps over the lazy dog", 20,
			"the quick brown fox\njumps over the lazy\ndog"},
		{"bullet", "  - each session observed sends its full text", 24,
			"  - each session\n    observed sends its\n    full text"},
		{"star", "* one two three four five", 12, "* one two\n  three four\n  five"},
		{"numbered", "  12. alpha beta gamma delta", 18, "  12. alpha beta\n      gamma delta"},
		{"indent only", "     learn.runner is set so it applies", 20,
			"     learn.runner is\n     set so it\n     applies"},
		{"long word overflows", "see s3://bucket-with-a-very-long-name/prefix/ now", 20,
			"see\ns3://bucket-with-a-very-long-name/prefix/\nnow"},
		{"long word first", "s3://bucket-with-a-very-long-name/prefix/ now", 20,
			"s3://bucket-with-a-very-long-name/prefix/\nnow"},
		{"backticks stay whole", "run `aws s3api delete-bucket --bucket b` once it is empty", 24,
			"run\n`aws s3api delete-bucket --bucket b`\nonce it is empty"},
		{"backticks fit", "then run `recall recur sync` again", 30,
			"then run `recall recur sync`\nagain"},
		{"unpaired backtick", "a ` b c d e f", 6, "a ` b\nc d e\nf"},
		{"double spaces", "alpha  beta  gamma", 12, "alpha  beta\ngamma"},
		{"no break", "abcdefghijklmnopqrstuvwxyz", 10, "abcdefghijklmnopqrstuvwxyz"},
		{"marker without text", "  - ", 2, "  - "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Line(tc.in, tc.width); got != tc.want {
				t.Errorf("Line(%q, %d) =\n%s\nwant\n%s", tc.in, tc.width, got, tc.want)
			}
			for _, l := range strings.Split(Line(tc.in, tc.width), "\n") {
				if strings.HasSuffix(l, " ") && strings.TrimSpace(l) != "" && l != tc.in {
					t.Errorf("line %q ends in a space", l)
				}
			}
		})
	}
}

func TestHang(t *testing.T) {
	got := Hang("  3. opus (unavailable: claude isn't on PATH)", 5, 24)
	want := "  3. opus (unavailable:\n     claude isn't on\n     PATH)"
	if got != want {
		t.Errorf("Hang =\n%s\nwant\n%s", got, want)
	}
	if got := Hang("Redaction: on. one two three", 2, 16); got != "Redaction: on.\n  one two three" {
		t.Errorf("Hang with a deeper indent = %q", got)
	}
}

func TestText(t *testing.T) {
	got := Text("first line is long\n  - second line too\n", 12)
	want := "first line\nis long\n  - second\n    line too\n"
	if got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestWriter(t *testing.T) {
	var b strings.Builder
	w := &Writer{W: &b, Width: 12}
	for _, p := range []string{"  - one two ", "three four\nfive six", " seven eight\n", "a tail with no newline"} {
		if _, err := w.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := b.String(), "  - one two\n    three\n    four\nfive six\nseven eight\n"; got != want {
		t.Errorf("Writer wrote %q, want %q", got, want)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), "  - one two\n    three\n    four\nfive six\nseven eight\na tail with\nno newline"; got != want {
		t.Errorf("after Flush, Writer wrote %q, want %q", got, want)
	}

	b.Reset()
	w = &Writer{W: &b}
	in := "a line far longer than any width at all\n"
	_, _ = w.Write([]byte(in))
	if b.String() != in || w.Flush() != nil {
		t.Errorf("width 0 wrote %q", b.String())
	}
}

// failing fails every write until ok is set.
type failing struct {
	b  strings.Builder
	ok bool
}

func (f *failing) Write(p []byte) (int, error) {
	if !f.ok {
		return 0, errors.New("disk full")
	}
	return f.b.Write(p)
}

// A failed write keeps what the Writer held and reports the error at Flush.
func TestWriterKeepsHeldTextOnError(t *testing.T) {
	f := &failing{}
	w := &Writer{W: f, Width: 12}
	if _, err := w.Write([]byte("  - one two ")); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write([]byte("three\n")); n != 0 || err == nil {
		t.Fatalf("Write to a failing writer = %d, %v", n, err)
	}
	if err := w.Flush(); err == nil {
		t.Error("Flush after a failed write returned no error")
	}
	f.ok, w.err = true, nil
	if _, err := w.Write([]byte("three\n")); err != nil {
		t.Fatal(err)
	}
	if got, want := f.b.String(), "  - one two\n    three\n"; got != want {
		t.Errorf("after the error, Writer wrote %q, want %q", got, want)
	}
}
