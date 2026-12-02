package prompt

import (
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func newFake(input string) (*Prompter, *FakeRaw, *strings.Builder) {
	raw := &FakeRaw{}
	var out strings.Builder
	return New(strings.NewReader(input), &out, raw.Raw), raw, &out
}

func balanced(t *testing.T, raw *FakeRaw, want int) {
	t.Helper()
	if in, out := raw.Counts(); in != want || out != want {
		t.Errorf("raw mode entered %d, restored %d; want %d each", in, out, want)
	}
}

var opts = []Option{{Label: "a local branch"}, {Label: "a pull request", Unavailable: "gh isn't signed in"}, {Label: "c"}}

func TestChooseEnterTakesDefault(t *testing.T) {
	p, raw, out := newFake("\r")
	got, err := p.Choose("Review?", "one line", opts, 2)
	if err != nil || got != 2 {
		t.Fatalf("Choose = %d, %v", got, err)
	}
	for _, want := range []string{"Review?\r\n", "one line\r\n", "  1. a local branch\r\n", "(unavailable: gh isn't signed in)", "Answer [3]: "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output misses %q:\n%q", want, out.String())
		}
	}
	balanced(t, raw, 1)
}

func TestChooseNumberAndRetry(t *testing.T) {
	p, raw, out := newFake("9\r2\r1\r")
	got, err := p.Choose("Review?", "", opts, 2)
	if err != nil || got != 0 {
		t.Fatalf("Choose = %d, %v", got, err)
	}
	if !strings.Contains(out.String(), "Type a number from 1 to 3") || !strings.Contains(out.String(), "a pull request is unavailable: gh isn't signed in") {
		t.Errorf("no retry or no reason:\n%q", out.String())
	}
	balanced(t, raw, 1)
}

func TestChooseBackspace(t *testing.T) {
	p, _, _ := newFake("1\x7f3\n")
	if got, err := p.Choose("Q", "", opts, 0); err != nil || got != 2 {
		t.Fatalf("Choose = %d, %v", got, err)
	}
}

// Ctrl-C and end of input both restore raw mode.
func TestInterruptAndEOFRestore(t *testing.T) {
	p, raw, _ := newFake("\x03")
	if _, err := p.Choose("Q", "", opts, 0); !errors.Is(err, ErrInterrupt) {
		t.Errorf("Ctrl-C = %v", err)
	}
	balanced(t, raw, 1)

	p, raw, _ = newFake("")
	if _, err := p.Confirm("Go?", true); !errors.Is(err, io.EOF) {
		t.Errorf("EOF = %v", err)
	}
	balanced(t, raw, 1)

	p, raw, _ = newFake("ab\x03")
	if _, err := p.Pick("Repos", "", []Item{{Label: "x"}}); !errors.Is(err, ErrInterrupt) {
		t.Errorf("Pick Ctrl-C = %v", err)
	}
	balanced(t, raw, 1)
}

func TestConfirm(t *testing.T) {
	for in, want := range map[string]bool{"\r": true, "y\r": true, "yes\r": true, "n\r": false, "maybe\r": false} {
		p, _, _ := newFake(in)
		if got, err := p.Confirm("Go?", true); err != nil || got != want {
			t.Errorf("%q: Confirm = %v, %v", in, got, err)
		}
	}
	p, _, out := newFake("\r")
	if got, _ := p.Confirm("Move?", false); got || !strings.Contains(out.String(), "Move? [y/N] ") {
		t.Errorf("default no: %v %q", got, out.String())
	}
}

func TestPickFiltersAndToggles(t *testing.T) {
	items := []Item{{Label: "~/src/alpha", Note: "5 sessions"}, {Label: "~/src/beta"}, {Label: "~/src/gamma"}}
	// Check the first, then filter to gamma and check it.
	p, raw, out := newFake(" gam \r")
	got, err := p.Pick("Repos", "", items)
	if err != nil || !reflect.DeepEqual(got, []int{0, 2}) {
		t.Fatalf("Pick = %v, %v", got, err)
	}
	if !strings.Contains(out.String(), "filter: gam\r\n> [ ] ~/src/gamma") {
		t.Errorf("filter not drawn:\n%q", out.String())
	}
	balanced(t, raw, 1)

	// Arrow down then space; Enter alone keeps none.
	p, _, _ = newFake("\x1b[B \r")
	if got, _ := p.Pick("Repos", "", items); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("arrow pick = %v", got)
	}
	p, _, _ = newFake("\r")
	if got, _ := p.Pick("Repos", "", items); len(got) != 0 {
		t.Errorf("none = %v", got)
	}
}

// \r\n is one Enter, also across questions.
func TestCRLFIsOneEnter(t *testing.T) {
	p, _, _ := newFake("2\r\nn\r")
	if got, err := p.Choose("Q", "", []Option{{Label: "a"}, {Label: "b"}}, 0); err != nil || got != 1 {
		t.Fatalf("Choose = %d, %v", got, err)
	}
	if ok, err := p.Confirm("Go?", true); err != nil || ok {
		t.Errorf("Confirm after CRLF = %v, %v; want the typed n", ok, err)
	}
}

// Delete types nothing, and a lone Esc doesn't swallow the next key.
func TestEscapeKeys(t *testing.T) {
	p, _, _ := newFake("ab\x1b[3~c\r")
	if line, err := p.readLine(); err != nil || line != "abc" {
		t.Errorf("Delete: %q, %v", line, err)
	}
	p, _, _ = newFake("\x1bx\r")
	if line, err := p.readLine(); err != nil || line != "x" {
		t.Errorf("lone Esc: %q, %v", line, err)
	}
}

// "N more" counts only the rows below the scrolled window.
func TestPickMoreCountsRowsBelow(t *testing.T) {
	var items []Item
	for i := 0; i < 15; i++ {
		items = append(items, Item{Label: string(rune('a' + i))})
	}
	down := strings.Repeat("\x1b[B", 12)
	p, _, out := newFake(down + "\r")
	if _, err := p.Pick("Q", "", items); err != nil {
		t.Fatal(err)
	}
	last := out.String()[strings.LastIndex(out.String(), "filter:"):]
	if !strings.Contains(last, "... 2 more") {
		t.Errorf("after scrolling to row 13 of 15:\n%q", last)
	}
	if !strings.Contains(out.String(), "... 5 more") {
		t.Errorf("first screen:\n%q", out.String())
	}
}

// SIGINT, like SIGTERM, restores the terminal before exiting.
func TestGuardRestoresOnSIGINT(t *testing.T) {
	restored := make(chan struct{})
	exited := make(chan int, 1)
	stop := guard(func() { close(restored) }, func(code int) { exited <- code })
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exited:
		<-restored
		if code != 130 {
			t.Errorf("exit code %d, want 130", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SIGINT didn't restore")
	}
}

// Enter takes the default, and a refused answer asks again.
func TestAsk(t *testing.T) {
	p, raw, out := newFake("\r")
	if got, err := p.Ask("Model?", "help", "sonnet", nil); err != nil || got != "sonnet" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	if !strings.Contains(out.String(), "Model?\r\nhelp\r\nAnswer [sonnet]: ") {
		t.Errorf("prompt:\n%q", out.String())
	}
	balanced(t, raw, 1)

	only := func(s string) error {
		if s != "" && s != "high" {
			return errors.New("type high, or Enter for none")
		}
		return nil
	}
	p, _, out = newFake("huge\r high \r")
	if got, err := p.Ask("Effort?", "", "", only); err != nil || got != "high" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	if !strings.Contains(out.String(), "Answer: huge\r\n\"huge\" is refused: type high, or Enter for none\r\n") {
		t.Errorf("no refusal:\n%q", out.String())
	}
	p, _, _ = newFake("\x03")
	if _, err := p.Ask("Q", "", "", nil); !errors.Is(err, ErrInterrupt) {
		t.Errorf("Ctrl-C = %v", err)
	}
}

// End of input with nothing typed is io.EOF, also after a refused answer;
// CRLF and LF each end one answer.
func TestAskEOFAndLineEndings(t *testing.T) {
	p, raw, _ := newFake("")
	if _, err := p.Ask("Q", "", "def", nil); !errors.Is(err, io.EOF) {
		t.Errorf("EOF = %v", err)
	}
	balanced(t, raw, 1)
	p, _, _ = newFake("a\r\nb\n\r")
	for _, want := range []string{"a", "b", "d"} {
		if got, err := p.Ask("Q", "", "d", nil); err != nil || got != want {
			t.Errorf("Ask = %q, %v; want %q", got, err, want)
		}
	}
	p, raw, _ = newFake("bad\r")
	if _, err := p.Ask("Q", "", "", func(s string) error {
		if s == "bad" {
			return errors.New("no")
		}
		return nil
	}); !errors.Is(err, io.EOF) {
		t.Errorf("refused then EOF = %v", err)
	}
	balanced(t, raw, 1)
}

// Asked hears each question once, with its kind, however often a bad
// answer repeats it.
func TestAskedHearsEachQuestion(t *testing.T) {
	p, _, _ := newFake("9\r\r\ry\rx\r\r")
	var got []string
	p.Asked = func(k Kind, q string) {
		got = append(got, map[Kind]string{Choice: "choice", YesNo: "yesno", Text: "text", Checklist: "checklist"}[k]+" "+q)
	}
	if _, err := p.Choose("Pick?", "", opts, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Confirm("Sure?", false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Ask("Name?", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pick("Which?", "", []Item{{Label: "a"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"choice Pick?", "yesno Sure?", "text Name?", "checklist Which?"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("asked = %q, want %q", got, want)
	}
}

func TestWidthWrapsQuestionsAndOptions(t *testing.T) {
	long := []Option{
		{Label: "the last 7 days: 3 observe call(s), about $0.06 (about 9.0k input tokens on sonnet)"},
		{Label: "opus", Unavailable: "claude isn't on PATH, so it can't run here"},
	}
	for _, width := range []int{40, 80} {
		p, _, out := newFake("\r")
		p.Width = func() int { return width }
		if _, err := p.Choose("See results now? Init observes your sessions after you confirm.", "", long, 0); err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(out.String(), "\r\n") {
			if len(l) > width {
				t.Errorf("width %d: line %q is %d long", width, l, len(l))
			}
		}
		if !strings.Contains(out.String(), "\r\n     ") {
			t.Errorf("width %d: no continuation under the label:\n%q", width, out.String())
		}
	}

	p, _, out := newFake("\r")
	p.Width = func() int { return 40 }
	if _, err := p.Choose("Q", "", long, 0); err != nil {
		t.Fatal(err)
	}
	want := "  1. the last 7 days: 3 observe call(s),\r\n     about $0.06 (about 9.0k input\r\n     tokens on sonnet)\r\n" +
		"  2. opus (unavailable: claude isn't on\r\n     PATH, so it can't run here)\r\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("Choose at 40 =\n%q\nwant it to hold\n%q", out.String(), want)
	}

	p, _, out = newFake("x\r")
	p.Width = func() int { return 40 }
	if _, err := p.Ask("Which bucket should recall store archives in?", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "\r\nWhich bucket should recall store\r\narchives in?\r\n") {
		t.Errorf("Ask at 40 = %q", out.String())
	}

	p, _, out = newFake("\r")
	p.Width = func() int { return 40 }
	if _, err := p.Confirm("Move the claim from laptop-a to this machine now?", true); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Move the claim from laptop-a to this\r\nmachine now? [Y/n] ") {
		t.Errorf("Confirm at 40 = %q", out.String())
	}
}

// A row wider than the terminal would wrap and throw off the redraw.
func TestPickClipsRowsToWidth(t *testing.T) {
	items := []Item{{Label: "~/src/example.com/you/notes", Note: "a note long enough to wrap"}, {Label: "b"}}
	for _, tc := range []struct {
		name, keys string
		want       []string
	}{
		{"label too wide", "\x1b[B\r", []string{"> [ ] ...example.com/you/notes\r\n"}},
		{"long filter", "~/src/example.com/you/notes\r", []string{"filter: ...ample.com/you/notes\r\n", "> [ ] ...example.com/you/notes\r\n"}},
	} {
		p, _, out := newFake(tc.keys)
		p.Width = func() int { return 30 }
		if _, err := p.Pick("Which repos may get proposals to their own context files?", "", items); err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(out.String(), "\r\n") {
			if i := strings.LastIndex(l, "\x1b[J"); i >= 0 {
				l = l[i+3:]
			}
			if len(l) > 30 {
				t.Errorf("%s: line %q is %d long", tc.name, l, len(l))
			}
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: no %q in\n%q", tc.name, want, out.String())
			}
		}
	}
}

// A row cuts its note before its label, and the label's head before its tail.
func TestPickRow(t *testing.T) {
	const label, note = "~/src/example.com/you/notes", "a note long enough to wrap"
	for _, tc := range []struct {
		width int
		want  string
	}{
		{0, "> [ ] " + label + "  " + note},
		{80, "> [ ] " + label + "  " + note},
		{45, "> [ ] " + label + "  a note..."},
		{35, "> [ ] " + label},
		{33, "> [ ] " + label},
		{30, "> [ ] ...example.com/you/notes"},
	} {
		if got := pickRow("> [ ] ", label, note, tc.width); got != tc.want {
			t.Errorf("pickRow at %d = %q, want %q", tc.width, got, tc.want)
		}
	}
}
