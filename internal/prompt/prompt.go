// Package prompt asks questions on a terminal in raw mode: a numbered
// choice, a yes or no, a line of text, and a list to filter and check.
// recall init and recall config doctor ask through it, on golang.org/x/term.
// It reads an io.Reader and writes an io.Writer, and FakeRaw stands in for
// raw mode in tests.
package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/micahhausler/recall/internal/wrap"
	"golang.org/x/term"
)

// ErrInterrupt is Ctrl-C at a question.
var ErrInterrupt = errors.New("interrupted")

// Raw puts the terminal in raw mode and returns what restores it.
type Raw func() (restore func(), err error)

// Terminal is Raw for f, restored on SIGINT, SIGTERM, and SIGHUP too.
func Terminal(f *os.File) Raw {
	return func() (func(), error) {
		fd := int(f.Fd())
		old, err := term.MakeRaw(fd)
		if err != nil {
			return nil, err
		}
		return guard(func() { _ = term.Restore(fd, old) }, os.Exit), nil
	}
}

// restoreOn are the signals that restore the terminal before exiting.
var restoreOn = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}

// guard returns restore run once, also on a restoreOn signal, after which
// exit gets 128 plus the signal's number.
func guard(restore func(), exit func(int)) func() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, restoreOn...)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			signal.Stop(sigs)
			close(done)
			restore()
		})
	}
	go func() {
		select {
		case s := <-sigs:
			stop()
			code := 1
			if n, ok := s.(syscall.Signal); ok {
				code = 128 + int(n)
			}
			exit(code)
		case <-done:
		}
	}()
	return stop
}

// FakeRaw stands in for a terminal's raw mode and counts its use.
type FakeRaw struct {
	mu                sync.Mutex
	entered, restored int
}

// Raw is the fake's Raw.
func (f *FakeRaw) Raw() (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entered++
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.restored++
		})
	}, nil
}

// Counts reports how often raw mode was entered and restored.
func (f *FakeRaw) Counts() (entered, restored int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entered, f.restored
}

// Kind is the kind of answer a question takes.
type Kind int

const (
	// Choice picks one numbered option.
	Choice Kind = iota
	// YesNo is a yes or no.
	YesNo
	// Text is a typed line.
	Text
	// Checklist checks items in a list.
	Checklist
)

// Prompter asks questions on in and out.
type Prompter struct {
	in  *bufio.Reader
	out io.Writer
	raw Raw
	// Asked, when set, hears each question as it is asked.
	Asked func(k Kind, question string)
	// Width, when set, is the width to wrap and clip text at; 0 leaves it.
	Width func() int
	// afterCR: the last key was \r, so a \n right after it is the same Enter.
	afterCR bool
}

// New is a Prompter reading keys from in and drawing on out.
func New(in io.Reader, out io.Writer, raw Raw) *Prompter {
	return &Prompter{in: bufio.NewReader(in), out: out, raw: raw}
}

// Option is one answer to a Choose question; Unavailable, when set, says
// why it can't be picked.
type Option struct {
	Label       string
	Unavailable string
}

// Item is one entry in a Pick list.
type Item struct {
	Label, Note string
	Checked     bool
}

type key int

const (
	keyRune key = iota
	keyEnter
	keyBackspace
	keyUp
	keyDown
	keySpace
	keyInterrupt
	keyOther
)

// readKey reads one key press; \r\n is one Enter.
func (p *Prompter) readKey() (key, rune, error) {
	r, _, err := p.in.ReadRune()
	if err != nil {
		return 0, 0, err
	}
	if r == '\n' && p.afterCR {
		p.afterCR = false
		if r, _, err = p.in.ReadRune(); err != nil {
			return 0, 0, err
		}
	}
	p.afterCR = r == '\r'
	switch r {
	case '\r', '\n':
		return keyEnter, r, nil
	case 0x7f, 0x08:
		return keyBackspace, r, nil
	case 0x03:
		return keyInterrupt, r, nil
	case 0x04:
		return 0, 0, io.EOF
	case ' ':
		return keySpace, r, nil
	case 0x1b:
		return p.escape(), r, nil
	}
	if unicode.IsPrint(r) {
		return keyRune, r, nil
	}
	return keyOther, r, nil
}

// escape reads the rest of an escape sequence; a lone Esc leaves the next
// key unread.
func (p *Prompter) escape() key {
	b, err := p.in.ReadByte()
	if err != nil {
		return keyOther
	}
	if b != '[' && b != 'O' {
		_ = p.in.UnreadByte()
		return keyOther
	}
	for {
		c, err := p.in.ReadByte()
		if err != nil {
			return keyOther
		}
		if c >= '0' && c <= '9' || c == ';' {
			continue // a parameter, as in Delete's ESC [ 3 ~
		}
		switch c {
		case 'A':
			return keyUp
		case 'B':
			return keyDown
		}
		return keyOther
	}
}

// printf writes to out with raw mode's line endings.
func (p *Prompter) printf(format string, args ...any) {
	fmt.Fprint(p.out, strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", "\r\n"))
}

// withRaw runs f in raw mode and restores it however f returns.
func (p *Prompter) withRaw(f func() error) error {
	restore, err := p.raw()
	if err != nil {
		return err
	}
	defer restore()
	return f()
}

// readLine reads an echoed line; Ctrl-C is ErrInterrupt, and end of input
// with nothing typed is io.EOF.
func (p *Prompter) readLine() (string, error) {
	var b []rune
	for {
		k, r, err := p.readKey()
		if err != nil {
			if len(b) > 0 && errors.Is(err, io.EOF) {
				p.printf("\n")
				return string(b), nil
			}
			return "", err
		}
		switch k {
		case keyInterrupt:
			p.printf("^C\n")
			return "", ErrInterrupt
		case keyEnter:
			p.printf("\n")
			return string(b), nil
		case keyBackspace:
			if len(b) > 0 {
				b = b[:len(b)-1]
				p.printf("\b \b")
			}
		case keyRune, keySpace:
			b = append(b, r)
			p.printf("%c", r)
		}
	}
}

// say prints text wrapped to Width.
func (p *Prompter) say(text string) {
	p.printf("%s", wrap.Text(text, p.width()))
}

func (p *Prompter) width() int {
	if p.Width == nil {
		return 0
	}
	return p.Width()
}

func (p *Prompter) asked(k Kind, question string) {
	if p.Asked != nil {
		p.Asked(k, question)
	}
}

// Choose asks question with numbered options and returns the index picked;
// Enter takes def.
func (p *Prompter) Choose(question, help string, opts []Option, def int) (int, error) {
	p.asked(Choice, question)
	pick := def
	err := p.withRaw(func() error {
		p.say("\n" + question + "\n")
		if help != "" {
			p.say(help + "\n")
		}
		for i, o := range opts {
			line := fmt.Sprintf("  %d. %s", i+1, o.Label)
			if o.Unavailable != "" {
				line += " (unavailable: " + o.Unavailable + ")"
			}
			p.say(line + "\n")
		}
		for {
			p.printf("Answer [%d]: ", def+1)
			line, err := p.readLine()
			if err != nil {
				return err
			}
			line = strings.TrimSpace(line)
			if line == "" {
				return nil
			}
			n, err := strconv.Atoi(line)
			if err != nil || n < 1 || n > len(opts) {
				p.printf("Type a number from 1 to %d, or Enter for %d.\n", len(opts), def+1)
				continue
			}
			if why := opts[n-1].Unavailable; why != "" {
				p.say(fmt.Sprintf("%s is unavailable: %s\n", opts[n-1].Label, why))
				continue
			}
			pick = n - 1
			return nil
		}
	})
	return pick, err
}

// Confirm asks a yes or no question; Enter takes def, and any answer but
// y or yes is no.
func (p *Prompter) Confirm(question string, def bool) (bool, error) {
	p.asked(YesNo, question)
	yes := def
	err := p.withRaw(func() error {
		hint := "[y/N]"
		if def {
			hint = "[Y/n]"
		}
		p.say(question + " " + hint)
		p.printf(" ")
		line, err := p.readLine()
		if err != nil {
			return err
		}
		switch a := strings.ToLower(strings.TrimSpace(line)); a {
		case "":
		case "y", "yes":
			yes = true
		default:
			yes = false
		}
		return nil
	})
	return yes, err
}

// Ask asks for a line of text; Enter takes def, and an answer check
// refuses is asked again with its reason.
func (p *Prompter) Ask(question, help, def string, check func(string) error) (string, error) {
	p.asked(Text, question)
	answer := def
	err := p.withRaw(func() error {
		p.say("\n" + question + "\n")
		if help != "" {
			p.say(help + "\n")
		}
		for {
			if def != "" {
				p.printf("Answer [%s]: ", def)
			} else {
				p.printf("Answer: ")
			}
			line, err := p.readLine()
			if err != nil {
				return err
			}
			line = strings.TrimSpace(line)
			if line == "" {
				line = def
			}
			if check != nil {
				if err := check(line); err != nil {
					p.say(fmt.Sprintf("%q is refused: %v\n", line, err))
					continue
				}
			}
			answer = line
			return nil
		}
	})
	return answer, err
}

// pickRows is how many matching items Pick shows at once.
const pickRows = 10

// Pick shows items to check: typing filters, Up and Down move, Space
// checks or unchecks, and Enter returns the checked indexes in order.
func (p *Prompter) Pick(question, help string, items []Item) ([]int, error) {
	p.asked(Checklist, question)
	k := &picker{p: p, items: items, checked: make([]bool, len(items))}
	for i, it := range items {
		k.checked[i] = it.Checked
	}
	err := p.withRaw(func() error {
		p.say("\n" + question + "\n")
		if help != "" {
			p.say(help + "\n")
		}
		k.shown = k.match()
		k.draw()
		for {
			pressed, r, err := p.readKey()
			if err != nil {
				return err
			}
			if done, err := k.press(pressed, r); done {
				return err
			}
			k.draw()
		}
	})
	if err != nil {
		return nil, err
	}
	var out []int
	for i, c := range k.checked {
		if c {
			out = append(out, i)
		}
	}
	return out, nil
}

// picker is one Pick's state.
type picker struct {
	p       *Prompter
	items   []Item
	checked []bool
	filter  []rune
	// shown is the matching items' indexes; cursor indexes shown.
	shown         []int
	cursor, drawn int
}

// match is the indexes of the items whose label holds the filter.
func (k *picker) match() []int {
	f := strings.ToLower(string(k.filter))
	var out []int
	for i, it := range k.items {
		if strings.Contains(strings.ToLower(it.Label), f) {
			out = append(out, i)
		}
	}
	return out
}

// press handles one key; done ends the pick with err.
func (k *picker) press(pressed key, r rune) (done bool, err error) {
	switch pressed {
	case keyInterrupt:
		k.p.printf("^C\n")
		return true, ErrInterrupt
	case keyEnter:
		return true, nil
	case keyUp:
		if k.cursor > 0 {
			k.cursor--
		}
	case keyDown:
		if k.cursor < len(k.shown)-1 {
			k.cursor++
		}
	case keySpace:
		if k.cursor < len(k.shown) {
			k.checked[k.shown[k.cursor]] = !k.checked[k.shown[k.cursor]]
		}
	case keyBackspace:
		if len(k.filter) > 0 {
			k.filter = k.filter[:len(k.filter)-1]
		}
		k.shown, k.cursor = k.match(), 0
	case keyRune:
		if utf8.ValidRune(r) {
			k.filter = append(k.filter, r)
		}
		k.shown, k.cursor = k.match(), 0
	}
	return false, nil
}

// draw redraws the filter and the window of shown items over the last draw.
func (k *picker) draw() {
	p := k.p
	if k.drawn > 0 {
		p.printf("\x1b[%dA\r\x1b[J", k.drawn)
	}
	k.drawn = 0
	line := func(format string, args ...any) {
		p.printf(format+"\n", args...)
		k.drawn++
	}
	line("filter: %s", clipHead(string(k.filter), p.width()-len("filter: ")))
	if len(k.shown) == 0 {
		line("  (no match)")
	}
	start := 0
	if k.cursor >= pickRows {
		start = k.cursor - pickRows + 1
	}
	for n := start; n < len(k.shown) && n < start+pickRows; n++ {
		i := k.shown[n]
		mark, box := " ", "[ ]"
		if n == k.cursor {
			mark = ">"
		}
		if k.checked[i] {
			box = "[x]"
		}
		line("%s", pickRow(mark+" "+box+" ", k.items[i].Label, k.items[i].Note, p.width()))
	}
	if rest := len(k.shown) - (start + pickRows); rest > 0 {
		line("  ... %d more; type to filter", rest)
	}
}

// pickRow fits a row to width so it is one terminal line: it cuts the
// note first, and the label's head only when the label alone is too wide,
// since the label's tail tells repos apart.
func pickRow(prefix, label, note string, width int) string {
	row := prefix + label
	if note != "" {
		row += "  " + note
	}
	n := utf8.RuneCountInString(prefix + label)
	switch {
	case width <= 0 || utf8.RuneCountInString(row) <= width:
		return row
	case n+len("  ")+len("x...") <= width:
		return prefix + label + "  " + clip(note, width-n-len("  "))
	case n <= width:
		return prefix + label
	}
	return prefix + clipHead(label, width-utf8.RuneCountInString(prefix))
}

// clip cuts s to width, ending it in "...".
func clip(s string, width int) string {
	rs := []rune(s)
	if width <= 3 || len(rs) <= width {
		return s
	}
	return strings.TrimRight(string(rs[:width-3]), " ") + "..."
}

// clipHead cuts s to width, starting it with "..." and keeping its tail.
func clipHead(s string, width int) string {
	rs := []rune(s)
	if width <= 3 || len(rs) <= width {
		return s
	}
	return "..." + string(rs[len(rs)-(width-3):])
}
