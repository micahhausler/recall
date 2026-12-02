// Package wrap wraps terminal text at spaces so a long line continues
// under its own text rather than at column 0. It never splits a word or a
// span between backticks, so a path, URL, or command copies whole, and a
// width of 0 leaves the text as it is.
package wrap

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf8"
)

// Line wraps one line to width, continuing under its leading spaces and
// any "- ", "* ", or "N. " marker after them.
func Line(line string, width int) string {
	return Hang(line, indent(line), width)
}

// Text wraps each line of s with Line.
func Text(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = Line(l, width)
	}
	return strings.Join(lines, "\n")
}

// indent is the width of line's leading spaces and list marker.
func indent(line string) int {
	n := len(line) - len(strings.TrimLeft(line, " "))
	rest := line[n:]
	switch {
	case strings.HasPrefix(rest, "- "), strings.HasPrefix(rest, "* "):
		return n + 2
	}
	d := 0
	for d < len(rest) && rest[d] >= '0' && rest[d] <= '9' {
		d++
	}
	if d > 0 && strings.HasPrefix(rest[d:], ". ") {
		return n + d + 2
	}
	return n
}

// Hang wraps one line to width with continuation lines indented by indent.
// A word longer than the room left stays whole and runs past width.
func Hang(line string, indent, width int) string {
	if width <= 0 || utf8.RuneCountInString(line) <= width {
		return line
	}
	pad := []rune(strings.Repeat(" ", indent))
	cur := []rune(line)
	var out []string
	for len(cur) > width {
		breaks := breakpoints(cur, indent)
		if len(breaks) == 0 {
			break
		}
		b := breaks[0]
		for _, i := range breaks {
			if i <= width {
				b = i
			}
		}
		next := b
		for next < len(cur) && cur[next] == ' ' {
			next++
		}
		out = append(out, string(cur[:b]))
		cur = append(append([]rune{}, pad...), cur[next:]...)
	}
	return strings.Join(append(out, string(cur)), "\n")
}

// breakpoints are the indexes past indent where a run of spaces outside a
// backtick pair starts with more text after it.
func breakpoints(rs []rune, indent int) []int {
	inside := make([]bool, len(rs))
	open := -1
	for i, r := range rs {
		if r != '`' {
			continue
		}
		if open < 0 {
			open = i
			continue
		}
		for j := open; j <= i; j++ {
			inside[j] = true
		}
		open = -1
	}
	var out []int
	for i := indent + 1; i < len(rs); i++ {
		if rs[i] != ' ' || rs[i-1] == ' ' || inside[i] {
			continue
		}
		j := i
		for j < len(rs) && rs[j] == ' ' {
			j++
		}
		if j < len(rs) {
			out = append(out, i)
		}
	}
	return out
}

// Writer wraps each complete line written through it with Line, holding a
// partial line until its newline or Flush; Width 0 passes writes through.
// After a write error, Write and Flush return it and keep what is held.
type Writer struct {
	W     io.Writer
	Width int
	buf   []byte
	err   error
}

// Write wraps the complete lines in buf and p.
func (w *Writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.Width <= 0 && len(w.buf) == 0 {
		n, err := w.W.Write(p)
		w.err = err
		return n, err
	}
	held := len(w.buf)
	w.buf = append(w.buf, p...)
	i := bytes.LastIndexByte(w.buf, '\n')
	if i < 0 {
		return len(p), nil
	}
	if _, err := io.WriteString(w.W, Text(string(w.buf[:i]), w.Width)+"\n"); err != nil {
		w.buf, w.err = w.buf[:held], err
		return 0, err
	}
	w.buf = append(w.buf[:0], w.buf[i+1:]...)
	return len(p), nil
}

// Flush writes the partial line it holds, or returns an earlier error.
func (w *Writer) Flush() error {
	if w.err != nil || len(w.buf) == 0 {
		return w.err
	}
	if _, err := io.WriteString(w.W, Text(string(w.buf), w.Width)); err != nil {
		w.err = err
		return err
	}
	w.buf = w.buf[:0]
	return nil
}
